{
  description = "Zero-trust agentic AI platform. Secure by design.";
  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";
    nixpkgs-oapi-codegen.url = "github:NixOS/nixpkgs/e7a3ca8092b61ff85b6a45bf863ea2b2d6a661b3";
    flake-utils.url = "github:numtide/flake-utils";
    rust-overlay = {
      url = "github:oxalica/rust-overlay";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    nix2container = {
      url = "github:nlewo/nix2container";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };
  outputs = { nixpkgs, nixpkgs-oapi-codegen, flake-utils, nix2container, rust-overlay, ... }:
    flake-utils.lib.eachSystem [ "x86_64-linux" "aarch64-linux" ]
      (system:
        let
          pkgs = import nixpkgs { inherit system; overlays = [ rust-overlay.overlays.default ]; };
          # Shared by Make and the development shell. Versions come from flake.lock.
          generators = {
            controller-gen = pkgs.kubernetes-controller-tools;
            oapi-codegen = nixpkgs-oapi-codegen.legacyPackages.${system}.oapi-codegen;
            protobuf = pkgs.protobuf;
            protoc-gen-go = pkgs.protoc-gen-go;
            protoc-gen-go-grpc = pkgs.protoc-gen-go-grpc;
            sqlc = pkgs.sqlc;
            yamlfmt = pkgs.yamlfmt;
          };
          otel = pkgs.callPackage ./opencode/plugin-otel/default.nix { };
          agentgateway = pkgs.callPackage ./hack/agentgateway/default.nix { };
          # OpenCode ships breaking changes in minor releases, so pin the exact version.
          opencode = pkgs.stdenvNoCC.mkDerivation (finalAttrs:
            let
              release = {
                x86_64-linux = {
                  arch = "x64-baseline";
                  hash = "sha256-G/UJ6AVbAGk78U0WI/10cSp8bBB1ZeKs84BElE51Ndc=";
                  pty = {
                    arch = "x64";
                    hash = "sha256-v/JXlVet6T/gUhMhm2CzfyGsyU1Rn92o9c4FLC7p9AU=";
                  };
                };
                aarch64-linux = {
                  arch = "arm64";
                  hash = "sha256-bHOQo5GRewwkGhUwsu+0CsclXZosSd02P1x9yBeK2us=";
                  pty = {
                    arch = "arm64";
                    hash = "sha256-XAy5MQMrmujiYfsT7ZW5qiuGIoPm/5pCz4t49XtMHc0=";
                  };
                };
              }.${system};
              # OpenCode extracts its embedded terminal daemon at runtime, where
              # autoPatchelfHook cannot reach it, so ship the same build patched.
              pty = pkgs.fetchurl {
                url = "https://registry.npmjs.org/@opencode/pty-linux-${release.pty.arch}-gnu/-/pty-linux-${release.pty.arch}-gnu-0.6.0.tgz";
                inherit (release.pty) hash;
              };
            in
            {
              pname = "opencode";
              version = (builtins.fromJSON (builtins.readFile ./opencode/config/package.json)).devDependencies."@opencode/plugin";
              src = pkgs.fetchurl {
                url = "https://github.com/anomalyco/opencode/releases/download/v${finalAttrs.version}/opencode-linux-${release.arch}.tar.gz";
                inherit (release) hash;
              };
              nativeBuildInputs = [ pkgs.autoPatchelfHook pkgs.makeBinaryWrapper ];
              dontBuild = true;
              dontStrip = true;
              sourceRoot = ".";
              installPhase = ''
                runHook preInstall
                install -Dm755 opencode "$out/bin/opencode"
                tar -xzf ${pty} package/bin/opencode-pty
                if ! grep -qaF "$(sha256sum package/bin/opencode-pty | cut -d' ' -f1)" opencode; then
                  echo "opencode-pty differs from the build embedded in OpenCode ${finalAttrs.version}" >&2
                  exit 1
                fi
                install -Dm755 package/bin/opencode-pty "$out/libexec/opencode-pty"
                runHook postInstall
              '';
              postFixup = ''
                wrapProgram "$out/bin/opencode" \
                  --set OPENCODE_DISABLE_AUTOUPDATE true \
                  --set OPENCODE_PTY_BIN "$out/libexec/opencode-pty" \
                  --suffix PATH : ${pkgs.lib.makeBinPath [ pkgs.ripgrep ]} \
                  --prefix LD_LIBRARY_PATH : ${pkgs.lib.makeLibraryPath [ pkgs.stdenv.cc.cc.lib pkgs.wayland ]}
              '';
            });
          cli = pkgs.buildGo127Module {
            pname = "agentz";
            version = "0.1.0";
            src = pkgs.lib.fileset.toSource {
              root = ./.;
              fileset = pkgs.lib.fileset.unions [
                ./go.mod
                ./go.sum
                ./cmd
                ./internal
                ./pkg
              ];
            };
            subPackages = [ "cmd/agentz" ];
            ldflags = [ "-s" "-w" ];
            vendorHash = "sha256-KzICoNxlUHJ2YrP5wPlOSSd14Z18nhzbcWzBiEvxjNw=";
          };
          nodeModules = pkgs.stdenvNoCC.mkDerivation {
            pname = "opencode-config-node_modules";
            version = "0.1.0";
            src = ./opencode/config;

            nativeBuildInputs = [ pkgs.bun ];
            dontConfigure = true;

            buildPhase = ''
              runHook preBuild

              export HOME="$TMPDIR"
              export BUN_INSTALL_CACHE_DIR="$(mktemp -d)"
              # Plugins import the OpenCode SDK for types only. The host supplies it at runtime.
              bun install --frozen-lockfile --ignore-scripts --production

              runHook postBuild
            '';

            installPhase = ''
              runHook preInstall
              mkdir -p "$out"
              cp -R node_modules "$out/"
              runHook postInstall
            '';

            dontFixup = true;
            outputHashMode = "recursive";
            outputHashAlgo = "sha256";
            # Optional native packages differ by platform. Sharing a hash
            # would let an Arm build reuse x64 node_modules from the cache.
            outputHash = {
              x86_64-linux = "sha256-Zuls5PNn+6qKz3Ie72J9SrzlVkCvovvPFjjEkSXF+Aw=";
              aarch64-linux = "sha256-lzUmDhBoFVrSuntORS1DxP6yft6ASR5vZZEk1Muvjpk=";
            }.${system};
          };
          cfg = pkgs.runCommand "opencode-config" { } ''
            mkdir -p \
              "$out/lib" \
              "$out/node_modules" \
              "$out/plugins/opencode-plugin-otel" \
              "$out/skills" \
              "$out/tools"

            cp -R ${otel}/. "$out/plugins/opencode-plugin-otel/"
            cp -R ${nodeModules}/node_modules/. "$out/node_modules/"
            cp -R ${./opencode/config/lib}/. "$out/lib/"
            cp -R ${./opencode/config/plugins}/. "$out/plugins/"
            cp -R ${./opencode/config/tools}/. "$out/tools/"
            cp -R ${./opencode/skills}/. "$out/skills/"
            cp ${./opencode/config/bun.lock} "$out/bun.lock"
            cp ${./opencode/config/package.json} "$out/package.json"

            # OpenCode v2 loads /etc/opencode as managed configuration above
            # every other source and discovers its plugins/ entries itself.
            # Keep Agent-specific settings in the rendered per-Agent file.
            cat > "$out/opencode.json" <<'EOF'
            {
              "$schema": "https://opencode.ai/config.json",
              "share": "disabled"
            }
            EOF
          '';
          n2c = import nix2container { inherit pkgs; };
          runtimePackages = [
            pkgs.cacert
            pkgs.stdenv.cc.cc.lib
            pkgs.bashInteractive
            pkgs.coreutils-full
            pkgs.git
          ];
          opencodeEtc = pkgs.runCommand "opencode-etc" { } ''
            mkdir -p "$out/etc/opencode"
            cp -R ${cfg}/. "$out/etc/opencode/"
          '';
          opencodeAgentRuntime = pkgs.buildEnv {
            name = "opencode-runtime";
            paths = [
              (pkgs.writeShellScriptBin "opencode" ''
                if [ -z "''${XDG_CONFIG_HOME:-}" ]; then
                  export XDG_CONFIG_HOME="/etc"
                fi
                export OPENCODE_DISABLE_PROJECT_CONFIG=1
                export OPENCODE_DISABLE_MODELS_FETCH=1
                # Lets tools read a sender's local time, such as with TZ=Asia/Kolkata date.
                export TZDIR="''${TZDIR:-${pkgs.tzdata}/share/zoneinfo}"
                export LD_LIBRARY_PATH="${pkgs.lib.makeLibraryPath [ pkgs.stdenv.cc.cc.lib ]}"
                exec ${opencode}/bin/opencode "$@"
              '')
              opencodeEtc
              (pkgs.writeTextDir "etc/profile" ''
                case $- in *i*) ;; *) return ;; esac
                [ -n "''${BASH_VERSION:-}" ] || return
                [ "''${OPENCODE_TERMINAL:-}" = 1 ] || return
                [ -z "''${NO_COLOR:-}" ] || return
                case ''${TERM:-} in
                  xterm*|screen*|tmux*|rxvt*|linux) ;;
                  *) return ;;
                esac

                # Preserve custom prompts. User login files can override this.
                # Readline must exclude escape sequences from prompt width.
                case ''${PS1:-} in
                  ""|'\s-\v\$ ')
                    . ${pkgs.git}/share/git/contrib/completion/git-prompt.sh
                    PS1='\[\e[32m\]\u@\h\[\e[0m\]\[\e[34m\]$(__git_ps1 ":%s")\[\e[0m\]$ '
                    ;;
                esac
                if [ -z "''${LS_COLORS+x}" ]; then
                  eval "$(dircolors -b)"
                fi
                alias ls >/dev/null 2>&1 || alias ls='ls --color=auto'
              '')
            ] ++ runtimePackages ++ [ cli ];
            pathsToLink = [
              "/bin"
              "/etc"
            ];
          };
          # Releases change OpenCode, its config and the AgentZ glue. Splitting
          # them from the stable dependencies keeps release layers small.
          runtimeLayers = pkgs.runCommand "runtime-layers.json"
            {
              __structuredAttrs = true;
              exportReferencesGraph = {
                runtime = [ opencodeAgentRuntime ];
                stable = runtimePackages ++ [ opencode ];
              };
              inherit opencode;
              opencodeConfig = opencodeEtc;
              nativeBuildInputs = [ pkgs.jq ];
            } ''
            jq '
              . as $g
              | ($g.stable | map(.path) - [$g.opencode]) as $stable
              | {
                  stable: ($stable | sort),
                  opencode: [$g.opencode],
                  config: [$g.opencodeConfig],
                  cli: ($g.runtime | map(.path) - $stable - [$g.opencode, $g.opencodeConfig] | sort)
                }
            ' .attrs.json > "$out"
          '';
          environmentNix = pkgs.writeText "environment.nix" ''
            { packages, defaultPackages }:
            let
              pkgs = import ${nixpkgs} {
                system = "${system}";
                config.allowUnfree = true;
                overlays = [ ];
              };
              words = s: pkgs.lib.filter (w: w != "") (pkgs.lib.splitString " " s);
            in
            import ${./hack/environment/default.nix} {
              inherit pkgs;
              inherit (import ${nix2container} { inherit pkgs; }) nix2container;
              runtime = builtins.storePath "${opencodeAgentRuntime}";
              runtimeLayers = builtins.storePath "${runtimeLayers}";
              packages = words packages;
              defaultPackages = words defaultPackages;
            }
          '';
          builderRuntime = pkgs.writeShellApplication {
            name = "build-environment";
            runtimeInputs = [
              pkgs.amazon-ecr-credential-helper
              pkgs.coreutils
              pkgs.gnugrep
              pkgs.gnused
              pkgs.nix
              n2c.nix2container-bin
              n2c.skopeo-nix2container
            ];
            runtimeEnv.environment = environmentNix;
            text = builtins.readFile ./hack/environment/build.sh;
          };
        in
        {
          formatter = pkgs.nixpkgs-fmt;
          apps = builtins.mapAttrs
            (name: package: {
              type = "app";
              program = "${package}/bin/${name}";
            })
            generators;
          packages = generators // rec {
            inherit agentgateway;
            agentgatewayImage = pkgs.dockerTools.buildLayeredImage {
              name = "public.ecr.aws/k9v9d5v2/agentz/agentgateway";
              tag = "latest";
              contents = [ agentgateway pkgs.cacert ];
              extraCommands = "mkdir -m 1777 tmp";
              config = {
                User = "65532";
                WorkingDir = "/";
                Entrypoint = [ "${agentgateway}/bin/agentgateway" ];
                Env = [
                  "SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt"
                  "AGENTGATEWAY_ENV=container"
                ];
              };
            };
            inherit builderRuntime;
            # Agents mount an environment image at /nix, so the base image holds
            # no store paths. It holds only the agentz identity and links into the runtime.
            agentImage = pkgs.dockerTools.buildLayeredImage {
              name = "public.ecr.aws/k9v9d5v2/agentz/agent";
              tag = "latest";
              fakeRootCommands = ''
                mkdir -p bin usr/bin etc home/agentz tmp
                ln -s /nix/var/agentz/runtime/bin/sh bin/sh
                ln -s /nix/var/agentz/runtime/bin/bash bin/bash
                ln -s /nix/var/agentz/runtime/bin/env usr/bin/env
                ln -s /nix/var/agentz/runtime/etc/opencode etc/opencode
                ln -s /nix/var/agentz/runtime/etc/profile etc/profile
                printf '%s\n' 'root:x:0:0::/root:/bin/sh' 'agentz:x:1000:1000::/home/agentz:/bin/bash' >etc/passwd
                printf '%s\n' 'root:x:0:' 'agentz:x:1000:' >etc/group
                chown 1000:1000 home/agentz
                chmod 1777 tmp
              '';
              config = {
                User = "1000:1000";
                WorkingDir = "/home/agentz";
                Env = [
                  "HOME=/home/agentz"
                  "USER=agentz"
                  "PATH=/nix/var/agentz/sandbox/bin:/nix/var/agentz/runtime/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
                  "SSL_CERT_FILE=/nix/var/agentz/runtime/etc/ssl/certs/ca-bundle.crt"
                ];
                Entrypoint = [ "opencode" ];
              };
            };
            # Runs the OpenCode v1 to v2 migration Jobs (hack/migrations/opencode-v2)
            # offline on Agent volumes. The agent image holds no OpenCode of its own.
            opencodeMigrationImage = pkgs.dockerTools.buildLayeredImage {
              name = "public.ecr.aws/k9v9d5v2/agentz/opencode-migration";
              tag = "latest";
              contents = [ opencode pkgs.bash pkgs.coreutils ];
              fakeRootCommands = ''
                mkdir -p etc home/agentz tmp
                printf '%s\n' 'root:x:0:0::/root:/bin/bash' 'agentz:x:1000:1000::/home/agentz:/bin/bash' >etc/passwd
                printf '%s\n' 'root:x:0:' 'agentz:x:1000:' >etc/group
                chown 1000:1000 home/agentz
                chmod 1777 tmp
              '';
              config = {
                User = "1000:1000";
                WorkingDir = "/tmp";
                Env = [
                  "HOME=/home/agentz"
                  "PATH=/bin"
                  "OPENCODE_DISABLE_MODELS_FETCH=1"
                  "OPENCODE_DISABLE_PROJECT_CONFIG=1"
                ];
              };
            };
            builderImage = pkgs.dockerTools.buildLayeredImage {
              name = "public.ecr.aws/k9v9d5v2/agentz/builder";
              tag = "latest";
              contents = [
                builderRuntime
                pkgs.bashInteractive
                pkgs.coreutils
                pkgs.dockerTools.fakeNss
                (pkgs.writeTextDir "etc/nix/nix.conf" ''
                  build-users-group =
                  experimental-features = nix-command
                  sandbox = false
                  # Unsandboxed builds share /homeless-shelter, and parallel
                  # builds can trip Nix's purity check on it.
                  max-jobs = 1
                '')
                (pkgs.writeTextDir "etc/containers/registries.conf" ''
                  credential-helpers = [ "containers-auth.json", "ecr-login" ]
                '')
              ];
              includeNixDB = true;
              extraCommands = "mkdir -p root var && mkdir -m 1777 tmp var/tmp";
              config = {
                Entrypoint = [ "${builderRuntime}/bin/build-environment" ];
                Env = [
                  "HOME=/root"
                  "USER=root"
                  "PATH=/bin"
                  "NIX_SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt"
                  "SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt"
                ];
              };
            };
          };
          devShells.default = pkgs.mkShell {
            packages = builtins.attrValues generators ++ (with pkgs; [
              nixd
              nixpkgs-fmt
              go_1_27
              go-tools
              gotools
              gofumpt
              gopls
              goreleaser
              golangci-lint
              grpcurl
              postgresql_18
              bun
              python3
              nodejs_26
              package-version-server
              yq-go
              kind
              yamllint
              yaml-language-server
              helm-ls
              opencode
              spire
            ]);
          };
        });
}
