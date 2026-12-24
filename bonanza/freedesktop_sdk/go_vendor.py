"""Vendors Go modules like the go_mod_vendor source of buildstream-plugins-community."""

import os
import sys


def vendor(source, path, destination, unzip):
    """Mimics "go mod vendor"."""
    with open(destination + "/go.mod", encoding="utf-8") as f:
        lines = [line.split() for line in f]
    explicit = {p[0] for p in lines if len(p) > 1 and p[1].startswith("v")}
    # replace <module> <version> => <module> <version>
    replaced = {(p[4], p[5]): (p[1], p[2]) for p in lines if len(p) == 6 and p[0] == "replace"}
    if any(len(p) > 3 and p[0] == "replace" and len(p) != 6 for p in lines):
        sys.exit("Unsupported replace directive in go.mod")
    vendor = destination + "/vendor"
    os.makedirs(vendor, exist_ok=True)
    output = []
    for i, module in enumerate(source["files"]):
        name, version = module["module"], module["version"]
        original, original_version = replaced.get((name, version), (name, version))
        directory = "%s/%s" % (vendor, original)
        unzip("%s/%d/file" % (path, i), directory, "%s@%s/" % (name, version))
        if original in explicit:
            output.append("# %s %s" % (original, original_version) + (
                " => %s %s" % (name, version) if original != name or original_version != version else ""))
            go = ""
            if os.path.exists(directory + "/go.mod"):
                with open(directory + "/go.mod", encoding="utf-8") as f:
                    go = next(("; " + line.rstrip("\n") for line in f if line.startswith("go ")), "")
            output.append("## explicit" + go)
        else:
            output.append("# " + name)
        for root, directories, files in os.walk(directory):
            directories.sort()
            if "go.mod" in files or any(f.endswith(".go") for f in files):
                output.append(os.path.relpath(root, vendor))
    with open(vendor + "/modules.txt", "a", encoding="utf-8") as f:
        f.writelines(line + "\n" for line in output)
