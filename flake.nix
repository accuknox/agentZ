{
  description = "Zero-trust agentic AI platform. Secure by design.";
  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";
    nixpkgs-opencode.url = "github:NixOS/nixpkgs/cc7b3085faa8afd50cde4251e4dba9fa86c0cedd";
    nixpkgs-oapi-codegen.url = "github:NixOS/nixpkgs/e7a3ca8092b61ff85b6a45bf863ea2b2d6a661b3";
    flake-utils.url = "github:numtide/flake-utils";
  };
  outputs = { nixpkgs, nixpkgs-opencode, nixpkgs-oapi-codegen, flake-utils, ... }:
    flake-utils.lib.eachSystem [ "x86_64-linux" "aarch64-linux" ]
      (system:
        let
          pkgs = import nixpkgs { inherit system; };
          # Shared by Make and the development shell; versions come from flake.lock.
          generators = {
            controller-gen = pkgs.kubernetes-controller-tools;
            oapi-codegen = nixpkgs-oapi-codegen.legacyPackages.${system}.oapi-codegen;
            sqlc = pkgs.sqlc;
            yamlfmt = pkgs.yamlfmt;
          };
          otel = pkgs.callPackage ./opencode/plugin-otel/default.nix { };
          agentgateway = pkgs.callPackage ./hack/agentgateway/default.nix { };
          # OpenCode ships breaking changes in minor releases; pin the exact version.
          opencode = nixpkgs-opencode.legacyPackages.${system}.opencode.overrideAttrs (finalAttrs: old: {
            version = "2.4.3";
            src = old.src.override {
              tag = "v${finalAttrs.version}";
              hash = "sha256-pNxwS2rlG+P3513tUl2XojZBLzbMfaO3gr/EkgYZgfA=";
            };
            node_modules = old.node_modules.overrideAttrs { outputHash = "sha256-9xt5sfN+IaNltITuhitVM2ffRZZgFcwDLlxTu1H7bWY="; };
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
            vendorHash = "sha256-q423KPJFUgG9h9Og/P0O1Y/CJtQqz62nv5YiVWorWow=";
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
              # Plugins import the OpenCode SDK for types only; the host supplies it at runtime.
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
            # Optional native packages differ by platform; sharing a hash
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
            cp ${./opencode/config/openapi-ts.config.mjs} "$out/openapi-ts.config.mjs"
            cp ${./opencode/config/tsconfig.json} "$out/tsconfig.json"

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
            opencodePluginOtel = otel;
            opencodeConfigDir = cfg;
            opencodeAgentRuntime = pkgs.buildEnv {
              name = "opencode-runtime";
              paths = [
                (pkgs.writeShellScriptBin "opencode" ''
                  if [ -z "''${XDG_CONFIG_HOME:-}" ]; then
                    export XDG_CONFIG_HOME="/etc"
                  fi
                  export OPENCODE_DISABLE_PROJECT_CONFIG=1
                  export OPENCODE_DISABLE_MODELS_FETCH=1
                  export LD_LIBRARY_PATH="${pkgs.lib.makeLibraryPath [ pkgs.stdenv.cc.cc.lib ]}"
                  exec ${opencode}/bin/opencode "$@"
                '')
                (pkgs.runCommand "opencode-etc" { } ''
                  mkdir -p "$out/etc/opencode"
                  cp -R ${cfg}/. "$out/etc/opencode/"
                  # `opencode serve --service` reads its password here. The Agent
                  # controller mounts it from the Agent's OpenCode Secret.
                  ln -s /etc/agentz/opencode-service/service.json "$out/etc/opencode/service.json"
                '')
                (pkgs.runCommand "opencode-shell-paths" { } ''
                  mkdir -p "$out/usr/bin"
                  ln -s /bin/env "$out/usr/bin/env"
                  ln -s /bin/bash "$out/usr/bin/bash"
                '')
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
                pkgs.cacert
                pkgs.stdenv.cc.cc.lib
                pkgs.bashInteractive
                pkgs.coreutils-full
                pkgs.git
                cli
              ];
              pathsToLink = [
                "/bin"
                "/etc"
                "/usr/bin"
              ];
            };
            agentImage = pkgs.dockerTools.buildLayeredImage {
              name = "public.ecr.aws/k9v9d5v2/agentz/agent";
              tag = "latest";
              contents = [
                (pkgs.buildEnv {
                  name = "agent-root";
                  paths = [ opencodeAgentRuntime ];
                  pathsToLink = [
                    "/bin"
                    "/etc"
                    "/usr/bin"
                  ];
                })
              ];
              fakeRootCommands = ''
                ${pkgs.dockerTools.shadowSetup}

                groupadd -g 1000 agentz
                useradd \
                  -u 1000 \
                  -g 1000 \
                  -d /home/agentz \
                  -s ${pkgs.bashInteractive}/bin/bash \
                  agentz

                mkdir -p /home/agentz /tmp
                chown -R 1000:1000 /home/agentz
                chmod 1777 /tmp
              '';
              enableFakechroot = true;
              config = {
                User = "1000:1000";
                WorkingDir = "/home/agentz";
                Env = [
                  "HOME=/home/agentz"
                  "USER=agentz"
                  "PATH=/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin"
                  "SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt"
                ];
                Entrypoint = [ "opencode" ];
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
              nodejs
              package-version-server
              kubebuilder
              kustomize
              kind
              yamllint
              yaml-language-server
              helm-ls
              opencode
            ]);
          };
        });
}
