"""Compares the interface of an element to what the element installs.

    compare.py <interface> <artifact> <output>

Elements that get built with an interface of another should have the same result as with
its artifact. That is the case if both have the same files, and the ones that aren't
placeholders are identical. The output is a JSON list of the paths of which that isn't
true. Files with debugging information aren't in interfaces, as nothing builds with these.
"""

import json
import os
import sys

import build_element
import interfaces

DEBUG = "usr/lib/debug"


def contents(artifact, placeholders):
    """Maps paths to what should be the same."""
    result = {path: "directory" for path in artifact.directories}
    result |= {path: ("link", target) for path, target in artifact.links.items()}
    for path in artifact.files():
        full = "%s/files/%s" % (artifact.path, path)
        data = None
        if path not in placeholders:
            with open(full, "rb") as f:
                data = f.read()
        result[path] = os.access(full, os.X_OK), data
    return {path: value for path, value in result.items() if not (path + "/").startswith(DEBUG + "/")}


def differences(interface, artifact):
    interface = interfaces.Interface(interface)
    expected, found = (contents(a, interface.placeholders) for a in (build_element.Artifact(artifact), interface))
    # Only one of them may list the parents of what is excluded.
    parents = {"usr", "usr/lib"}
    return sorted(
        path for path in (expected.keys() | found.keys()) - parents if expected.get(path) != found.get(path))


if __name__ == "__main__":
    build_element.write(sys.argv[3], json.dumps(differences(*sys.argv[1:3])))
