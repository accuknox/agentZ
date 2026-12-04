{ pkgs, nix2container, runtime, runtimeLayers, packages, defaultPackages }:
let
  inherit (pkgs) lib;

  attrPath = lib.splitString ".";
  getPkg = name: lib.getAttrFromPath (attrPath name) pkgs;

  unknown = lib.filter
    (name:
      let pkg = builtins.tryEval (lib.attrByPath (attrPath name) null pkgs);
      in pkg.success && !lib.isDerivation pkg.value)
    packages;
  probe = lib.partition
    (name:
      let pkg = builtins.tryEval (getPkg name);
      in pkg.success && (builtins.tryEval pkg.value.drvPath).success)
    (lib.subtractLists unknown packages);
  kept = probe.right;
  broken = probe.wrong;

  # nixpkgs names language package sets <interpreter>Packages, and their
  # modules, such as python3Packages.requests, only work inside
  # pkgs.<interpreter>.withPackages.
  interpreterOf = name:
    let
      path = attrPath name;
      interpreter = lib.removeSuffix "Packages" (lib.head path);
    in
    if lib.length path > 1 && lib.hasSuffix "Packages" (lib.head path) && pkgs ? ${interpreter} && pkgs.${interpreter} ? withPackages
    then { inherit interpreter; module = lib.tail path; }
    else null;

  specs = map (name: { inherit name; use = interpreterOf name; }) kept;
  composed = lib.groupBy (spec: spec.use.interpreter) (lib.filter (spec: spec.use != null) specs);
  entries =
    lib.mapAttrsToList
      (interpreter: group: {
        name = interpreter;
        rank = 0;
        pkg = pkgs.${interpreter}.withPackages (ps: map (spec: lib.getAttrFromPath spec.use.module ps) group);
      })
      composed
    ++ map (spec: { inherit (spec) name; pkg = getPkg spec.name; rank = 1; })
      (lib.filter (spec: spec.use == null && !(composed ? ${spec.name})) specs);

  # buildEnv resolves collisions only between unequal priorities. Sort by
  # nixpkgs priority, then prefer a composed interpreter, then sort by name.
  # That gives every path a stable winner.
  priority = entry: entry.pkg.meta.priority or lib.meta.defaultPriority;
  ordered = lib.sort
    (a: b:
      if priority a != priority b then priority a < priority b
      else if a.rank != b.rank then a.rank < b.rank
      else a.name < b.name)
    entries;
  sandbox = pkgs.buildEnv {
    name = "agentz-sandbox";
    # Negative ranks keep explicit selections ahead of propagated paths.
    # lib.setPrio would rebuild meta through overrideAttrs and can lose
    # outputsToInstall, as it does for shellcheck.
    paths = lib.imap0
      (i: entry: entry.pkg // { meta = entry.pkg.meta // { priority = i - lib.length ordered; }; })
      ordered;
    pathsToLink = [ "/" ];
    # Priorities cannot resolve file-versus-directory collisions, but the
    # sort already put the preferred shape first.
    ignoreCollisions = true;
  };

  defaults = lib.concatMap
    (name:
      let pkg = getPkg name;
      in map (output: pkg.${output}) pkg.meta.outputsToInstall)
    (lib.intersectLists defaultPackages kept);
  layers = pkgs.runCommand "environment-layers.json"
    {
      __structuredAttrs = true;
      exportReferencesGraph.defaults = defaults;
      nativeBuildInputs = [ pkgs.jq ];
    } ''
    jq --slurpfile runtime ${runtimeLayers} '
      $runtime[0] as $r
      | [$r.stable, ([(.defaults // [])[].path] - ($r | add) | sort), $r.opencode, $r.config, $r.cli]
      | map(select(length > 0))
    ' .attrs.json > "$out"
  '';

  profiles = pkgs.runCommand "agentz-profiles" { } ''
    mkdir -p "$out/nix/var/agentz"
    ln -s ${runtime} "$out/nix/var/agentz/runtime"
    ln -s ${sandbox} "$out/nix/var/agentz/sandbox"
  '';
in
if unknown != [ ] then
  throw "unknown nix packages: ${lib.concatStringsSep ", " unknown}"
else if kept == [ ] then
  throw "no installable nix packages remain${lib.optionalString (broken != [ ]) " after dropping broken packages: ${lib.concatStringsSep ", " broken}"}"
else
  lib.warnIf (broken != [ ]) "dropping broken nix packages: ${lib.concatStringsSep ", " broken}"
    (nix2container.buildImage {
      name = "agentz-environment";
      layers = [
        (nix2container.buildLayer {
          deps = [ runtime ] ++ defaults;
          layersFile = layers;
        })
      ];
      copyToRoot = profiles;
      maxLayers = 31;
    })
