"""Vendors crates like the cargo2 source of buildstream-plugins-community."""

import json
import os
import shutil
import sys
import tarfile
import tomllib
import urllib.parse


def toml_value(value):
    if isinstance(value, dict):
        return "{%s}" % ", ".join("%s = %s" % (json.dumps(k), toml_value(v)) for k, v in value.items())
    if isinstance(value, list):
        return "[%s]" % ", ".join(map(toml_value, value))
    # JSON's escape sequences are valid, except for surrogate pairs.
    return json.dumps(value, ensure_ascii=False) if isinstance(value, (bool, int, float, str)) else str(value)


def write_toml(path, config):
    with open(path, "w", encoding="utf-8") as f:
        # Values have to precede the first table.
        for key, value in sorted(config.items(), key=lambda item: isinstance(item[1], dict)):
            if isinstance(value, dict):
                f.write("\n[%s]\n" % json.dumps(key))
                for name, inner in value.items():
                    f.write("%s = %s\n" % (json.dumps(name), toml_value(inner)))
            else:
                f.write("%s = %s\n" % (json.dumps(key), toml_value(value)))


def read_toml(path):
    with open(path, "rb") as f:
        return tomllib.load(f)


def inherit(config, workspace):
    """Resolves references to the workspace, of which the crate loses sight."""
    tables = [config] + list(config.get("target", {}).values())
    for table in tables:
        for key in ("dependencies", "dev-dependencies", "build-dependencies"):
            for name, details in table.get(key, {}).items():
                if isinstance(details, dict) and details.pop("workspace", False):
                    shared = workspace["dependencies"][name]
                    if not isinstance(shared, dict):
                        shared = {"version": shared}
                    features = shared.get("features", []) + details.get("features", [])
                    details.update(shared)
                    if features:
                        details["features"] = features
    package = config["package"]
    for key, value in package.items():
        if isinstance(value, dict) and "workspace" in value:
            package[key] = workspace["package"][key]
    if config.get("lints", {}).get("workspace") and workspace.get("lints"):
        config["lints"] = workspace["lints"]


def stage_git_crate(crate, checkout, target):
    """Moves one of the crates in a checkout to the target directory."""
    root = read_toml(checkout + "/Cargo.toml")
    if root.get("package", {}).get("name") == crate["name"]:
        found, config = checkout, root
    else:
        for directory, names, files in os.walk(checkout):
            names.sort()
            if "Cargo.toml" in files:
                found, config = directory, read_toml(directory + "/Cargo.toml")
                if config.get("package", {}).get("name") == crate["name"]:
                    break
        else:
            sys.exit("%s has no crate %s" % (crate["repo"], crate["name"]))
    if "workspace" in root:
        inherit(config, root["workspace"])
        write_toml(found + "/Cargo.toml", config)
    shutil.move(found, target)
    shutil.rmtree(checkout, ignore_errors=True)


def vendor(source, path, destination, checkout):
    """Stages all crates, and tells cargo to use them.

    Args:
      source: The source, in the format of resolve.py.
      path: Where fetch.py put them.
      destination: The directory of the project that needs them.
      checkout: Function that checks out a Git repository.
    """
    directory = os.path.join(destination, source["vendor_dir"])
    os.makedirs(directory, exist_ok=True)
    sources = {"crates-io": {"registry": source["registry"], "replace-with": "vendored-sources"}}
    for i, crate in enumerate(source["files"]):
        name = "%s-%s" % (crate["name"], crate["version"])
        target = "%s/%s" % (directory, name)
        if os.path.exists(target):
            sys.exit("Cargo does not support vendoring %s twice" % name)
        if "commit" in crate:
            temporary = target + "-tmp"
            os.mkdir(temporary)
            checkout(crate, "%s/%d" % (path, i), temporary)
            stage_git_crate(crate, temporary, target)
            section = {"git": crate["repo"], "replace-with": "vendored-sources"} | crate["query"]
            query = "?" + urllib.parse.urlencode(crate["query"]) if crate["query"] else ""
            sources["git+%s%s" % (crate["repo"], query)] = section
        else:
            with tarfile.open("%s/%d/file" % (path, i)) as tar:
                tar.extractall(directory, filter="tar")
        with open(target + "/.cargo-checksum.json", "w", encoding="utf-8") as f:
            json.dump({"package": crate.get("sha256"), "files": {}}, f)
    sources["vendored-sources"] = {"directory": source["vendor_dir"]}
    os.makedirs(destination + "/.cargo", exist_ok=True)
    write_toml(destination + "/.cargo/config.toml", {"source": sources})
