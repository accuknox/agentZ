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

  # Language packages such as python3Packages.requests only work inside
  # their interpreter's withPackages environment.
  interpreterOf = name:
    let
      pkg = getPkg name;
      path = attrPath name;
      interpreters = lib.filter
        (v: v.success && lib.isAttrs v.value && v.value ? withPackages && v.value ? pkgs)
        (map builtins.tryEval (lib.attrValues pkg));
      provides = interpreter: module:
        let found = builtins.tryEval (lib.attrByPath module null interpreter.pkgs);
        in found.success && lib.isDerivation found.value && found.value.outPath == pkg.outPath;
      matches = lib.concatMap
        (n:
          let module = lib.drop n path;
          in map (i: { interpreter = i.value; inherit module; })
            (lib.filter (i: provides i.value module) interpreters))
        (lib.reverseList (lib.range 1 (lib.length path - 1)));
    in
    lib.findFirst (_: true) null matches;

  specs = map (name: { inherit name; pkg = getPkg name; use = interpreterOf name; }) kept;
  outPath = drv: builtins.unsafeDiscardStringContext drv.outPath;
  composed = lib.groupBy (spec: outPath spec.use.interpreter) (lib.filter (spec: spec.use != null) specs);
  entries =
    lib.mapAttrsToList
      (_: group: {
        inherit (lib.head group) name;
        rank = 0;
        pkg = (lib.head group).use.interpreter.withPackages
          (ps: map (spec: lib.getAttrFromPath spec.use.module ps) group);
      })
      composed
    ++ map (spec: { inherit (spec) name pkg; rank = 1; })
      (lib.filter (spec: spec.use == null && !(composed ? ${outPath spec.pkg})) specs);

  # buildEnv resolves collisions only between unequal priorities. Keep the
  # nixpkgs priority, prefer a composed interpreter on a tie, then the name, so
  # every path has a stable winner.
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
    # Priorities cannot resolve file-versus-directory collisions; the sort
    # already put the preferred shape first.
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
