"""Kinds of elements that combine the results of many others."""

import os

from build_element import Tree, write


def merge(source, destination):
    """Moves the contents of a directory into another."""
    if os.path.isdir(source):
        os.makedirs(destination, exist_ok=True)
        for name in os.listdir(source):
            target = "%s/%s" % (destination, name)
            full = "%s/%s" % (source, name)
            if os.path.isdir(full) and not os.path.islink(full) and os.path.isdir(target):
                merge(full, target)
            else:
                if os.path.lexists(target):
                    os.unlink(target)
                os.rename(full, target)


def listing(root):
    return {
        os.path.relpath(os.path.join(directory, name), root)
        for directory, names, files in os.walk(root) for name in names + files
    }


def collect_integration(build, result):
    path = Tree(result).locate(build.spec["path"])
    write(path, "#!/bin/sh\nset -e\n\n" + "".join(
        "# integration commands from %s\n" % name + "".join(c + "\n\n" for c in commands)
        for _, names in build.spec["layout"] for name in names
        if (commands := build.artifacts[name].public["integration-commands"])))
    os.chmod(path, 0o755)
    return result


def compose(build, result):
    spec = build.spec
    names = [n for _, dependencies in spec["layout"] for n in dependencies]
    selection = bool(spec["include"] or spec["exclude"] or not spec["include-orphans"])
    if spec["integrate"]:
        build.stage_dependencies()
        if not selection:
            build.integrate()
            return build.stage.root
        before = listing(build.stage.root)
        build.integrate()
        after = listing(build.stage.root)
    else:
        before = after = set()
    # What dependencies install, plus what integration commands add.
    tree = Tree(result)
    for name in names:
        artifact = build.artifacts[name]
        selected = artifact.filter(spec["include"], spec["exclude"], spec["include-orphans"])
        artifact.stage(tree, selected=lambda p, s=selected: s(p) and not (p in before and p not in after))
    for path in sorted(after):
        source = "%s/%s" % (build.stage.root, path)
        existing = os.path.lexists("%s/%s" % (result, path))
        if path in before and not existing:
            continue
        if os.path.isdir(source) and not os.path.islink(source):
            tree.directory(path)
        elif not existing or not os.path.samestat(os.lstat(source), os.lstat("%s/%s" % (result, path))):
            full = tree.replace(path)
            if full:
                os.rename(source, full)
    return result


def flatpak_image(build, _):
    spec, everything, install = build.spec, "/buildstream/allfiles", "/buildstream/install"
    for location, names in spec["layout"]:
        for name in names:
            artifact = build.artifacts[name]
            if location == everything and (spec["include"] or spec["exclude"]):
                artifact.stage(build.stage, location, artifact.filter(spec["include"], spec["exclude"], True))
            else:
                artifact.stage(build.stage, location)
    for path in ("/proc", "/dev", "/tmp", everything, install + "/files"):
        build.stage.directory(path)
    for component in spec["component-ids"]:
        build.run(" ".join([
            "appstreamcli", "compose", "--components", component, "--result-root", install,
            "--prefix", spec["directory"], "--data-dir", everything + spec["directory"] + "/share",
            "--origin", component, everything,
        ]), spec["public"]["environment"], "/")
    build.stage.resolved = {"": ""}
    root = "%s/%s" % (build.stage.root, build.stage.directory(install))
    source = "%s/%s" % (build.stage.root, build.stage.directory(everything))
    if spec["component-type"] == "application":
        os.makedirs(root + "/export", exist_ok=True)
    for section, values in spec["metadata"].items():
        if section.startswith("Extension "):
            os.makedirs("%s/files/%s" % (root, values["directory"]), exist_ok=True)
    merge(source + "/" + spec["directory"].strip("/"), root + "/files")
    if spec["component-type"] == "runtime":
        merge(source + "/etc", root + "/files/etc")
    write(root + "/metadata", "".join(
        "[%s]\n%s\n" % (section, "".join("%s = %s\n" % item for item in values.items()))
        for section, values in spec["metadata"].items()))
    return root
