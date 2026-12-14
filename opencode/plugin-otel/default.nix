{ pkgs }:

let
  version = "2.1.0";
  src = pkgs.fetchFromGitHub {
    owner = "DEVtheOPS";
    repo = "opencode-plugin-otel";
    tag = "v${version}";
    hash = "sha256-pgfjdsy056yD20MukWobsxXE+EDrm745SGX3PyGnULw=";
  };

  nodeModules = pkgs.stdenvNoCC.mkDerivation {
    pname = "opencode-plugin-otel-node_modules";
    inherit version src;

    nativeBuildInputs = [ pkgs.bun ];
    dontConfigure = true;

    buildPhase = ''
      runHook preBuild

      export HOME="$TMPDIR"
      export BUN_INSTALL_CACHE_DIR="$(mktemp -d)"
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
    # Production dependencies are pure JavaScript, so every platform shares this hash.
    outputHash = "sha256-ruF1MvI39WZ38DE7AemUUXMaGmK/9MQHR1mOUtYI1aM=";
  };
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "opencode-plugin-otel";
  inherit version src;

  nativeBuildInputs = [ pkgs.bun ];
  dontConfigure = true;

  # The plugin requires @grpc/grpc-js at runtime, so dependencies stay external.
  buildPhase = ''
    runHook preBuild
    export HOME="$TMPDIR"
    bun build src/index.ts --outfile=index.js --target=node --packages=external
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    install -Dm644 index.js "$out/index.js"
    cp -R ${nodeModules}/node_modules "$out/node_modules"
    runHook postInstall
  '';
}
