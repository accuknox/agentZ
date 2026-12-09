{ pkgs }:

let
  version = "1.8.1-agentz.2";
  # Matches upstream rust-toolchain.toml; nixpkgs does not ship this release yet.
  rust = pkgs.rust-bin.stable."1.100.0".minimal;
  revision = "b22a72a024a29699b559ea8df2deb32c7bcb4ccf";
  src = pkgs.fetchFromGitHub {
    owner = "agentgateway";
    repo = "agentgateway";
    rev = revision;
    hash = "sha256-zymMG30yZ0tnLQ7oH75UCPd9O3li4bwwtVvxZb8ubXM=";
  };
  ui = pkgs.stdenvNoCC.mkDerivation {
    pname = "agentgateway-ui";
    inherit version src;
    pnpmRoot = "ui";
    pnpmDeps = pkgs.fetchPnpmDeps {
      pname = "agentgateway-ui";
      inherit version src;
      sourceRoot = "source/ui";
      pnpm = pkgs.pnpm_11;
      fetcherVersion = 4;
      hash = "sha256-lRxnsSb0hcZNlJMFSEoUj3xaPRCnfFe+SF5obugaO5Q=";
    };
    nativeBuildInputs = [ pkgs.nodejs pkgs.pnpm_11 pkgs.pnpmConfigHook ];
    buildPhase = ''
      runHook preBuild
      pnpm --dir ui build
      runHook postBuild
    '';
    installPhase = ''
      runHook preInstall
      cp -R ui/dist "$out"
      runHook postInstall
    '';
  };
in
(pkgs.makeRustPlatform { cargo = rust; rustc = rust; }).buildRustPackage {
  pname = "agentgateway";
  inherit version src;
  patches = [ ./telemetry.patch ./guardrails.patch ];
  cargoHash = "sha256-ySOH/TtxyijA8MoOCyLoGQOmwzT0V1uamsKHWrc3xhw=";
  # keep Cargo's vendored native libraries. The Nixpkgs hook requires system
  # AWS-LC and zstd and overrides the bundled jemalloc build.
  dontCargoUseSystemLibs = true;
  nativeBuildInputs = [ pkgs.cmake pkgs.pkg-config pkgs.protobuf ];
  cargoBuildFlags = [ "-p" "agentgateway-app" "--bin" "agentgateway" ];
  buildFeatures = [ "ui" ];
  doCheck = false;
  postPatch = ''
    patchShebangs tools/report_build_info.sh
  '';
  preBuild = ''
    cp -R ${ui} ui/dist
  '';
  # Install the executable without copying Cargo's complete dependency directory.
  installPhase = ''
    runHook preInstall
    install -Dm755 target/${pkgs.stdenv.hostPlatform.rust.rustcTarget}/release/agentgateway "$out/bin/agentgateway"
    runHook postInstall
  '';
  env = {
    VERSION = version;
    GIT_REVISION = "${revision}-agentz.2";
  } // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isAarch64 {
    JEMALLOC_SYS_WITH_LG_PAGE = "16";
  };
}
