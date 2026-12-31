#!/usr/bin/env python3
"""Updates freedesktop_sdk/needed.json, after a build of all elements.

    update_needed.py [<command>...]

The command is the one to build with, up to and including "build". The default is
bonanza_bazel build. It gets run in the current directory.

For each element that gets built with its own commands, needed.json has the ones in
its sandbox of which it needs what these build, rather than just their interface.
An element that isn't in there gets built with everything, so gets built again if
anything in its sandbox changes. One that needs more than what is in there has to be
built twice. Rules find out about both, but can only tell in the form of an error.

Names that start with "integration:" are programs. These are for elements that read what
integration commands create with that program.

Elements in partly_known are ones that this hasn't been done for since there are interfaces
of elements that filter others, or that use Autotools, Make or scripts. This also prints which
interfaces aren't accurate, and don't get used for that reason.
"""

import json
import os
import re
import subprocess
import sys

DIRECTORY = os.path.join(os.path.dirname(os.path.abspath(__file__)), "freedesktop_sdk")

# The same as in rules/extensions.bzl.
PARTS = 8


def parse(output):
    """Returns what the error of a needed_elements() has, or None if that's not what went wrong."""
    match = re.search(r"NEEDED<(\{.*?\})>", output, re.S)
    return json.loads(match[1]) if match else None


def merge(known, found, elements):
    """Returns the new contents of needed.json, without elements that are gone."""
    return known | {
        "needed": {
            name: [other for other in names if other in elements or other.startswith("integration:")]
            for name, names in sorted((known["needed"] | found).items()) if name in elements},
        "partly_known": [name for name in known["partly_known"] if name in elements and name not in found],
    }


def main():
    command = sys.argv[1:] or ["bonanza_bazel", "build"]
    path = DIRECTORY + "/needed.json"
    with open(path, encoding="utf-8") as f:
        known = json.load(f)
    with open(DIRECTORY + "/elements.json", encoding="utf-8") as f:
        elements = json.load(f)["elements"]
    found, differences = {}, {}
    for i in range(PARTS):
        result = subprocess.run(
            command + ["@needed_%d//:needed" % i], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            text=True, errors="replace", check=False)
        part = parse(result.stdout)
        if part is None:
            sys.exit("%s\nCould not build @needed_%d" % (result.stdout[-4000:], i))
        found |= part["needed"]
        differences |= part["differences"]
    result = merge(known, found, elements)
    with open(path, "w", encoding="utf-8") as f:
        f.write(json.dumps(result, indent=1) + "\n")
    for name, paths in sorted(differences.items()):
        print("The interface of %s differs: %s" % (name, " ".join(paths)))
    print("%d elements, of which %d changed" % (
        len(result["needed"]), sum(known["needed"].get(n) != v for n, v in result["needed"].items())))


if __name__ == "__main__":
    main()
