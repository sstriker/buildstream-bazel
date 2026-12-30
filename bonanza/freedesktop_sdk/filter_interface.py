"""Creates the interface of a filter element, out of that of the element it filters.

    filter_interface.py <element.json> <repository> <interface> <output>

A filter element only selects files of another by their path. As interfaces have the
same paths as artifacts, the same goes for these. So nothing has to be built to tell
what a filter element installs. For the format, see introspect.py. The repository is
that of the converted element that gets filtered.
"""

import json
import os
import shutil
import sys

import build_element


def load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def main():
    element, repository, interface, output = sys.argv[1:]
    spec = load(element)
    os.umask(0o022)
    output = os.path.abspath(output)
    os.makedirs(output)
    name = spec["layout"][0][1][0]
    build_element.Build(
        spec, None, None, None, output, {name: build_element.Artifact(os.path.abspath(interface))}).execute()
    selected = set(build_element.Artifact(output).files())
    placeholders, generated, needed = (
        {path: value for path, value in load("%s/%s.json" % (interface, name)).items() if path in selected}
        for name in ("placeholders", "generated", "needed"))
    for file, value in {
            "placeholders": placeholders,
            # Where convert_element.py has these.
            "generated": {path: "@%s//:conversion/installed/%s" % (repository, path) for path in generated},
            "needed": {path: [other for other in others if other in selected] for path, others in needed.items()},
            # Those of libraries that didn't get selected do no harm.
            "uses": load(interface + "/uses.json"),
    }.items():
        build_element.write("%s/%s.json" % (output, file), json.dumps(value, indent=0, sort_keys=True))
    if os.path.exists(interface + "/complete"):
        shutil.copyfile(interface + "/complete", output + "/complete")


if __name__ == "__main__":
    main()
