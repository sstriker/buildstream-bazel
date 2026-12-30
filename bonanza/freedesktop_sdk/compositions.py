"""Has builds depend on the elements that a compose element consists of.

A compose element without integration commands only merges what others install, and leaves
out some domains. So it doesn't have to exist for others to be staged on top of it: the same
follows from staging a filter element for each part, in the same order. That way, a build
that has a large image as its sandbox only needs the parts of it that it uses, as it does if
it depends on these itself.

Images still refer to the compose element, as they need all of it.
"""


def is_merge(element):
    return element.get("type") == "compose" and not element["integrate"]


def part_name(composition, name):
    return "%s/%s" % (composition.removesuffix(".bst"), name)


def expand(elements):
    """Changes the layouts of elements that run commands, and adds the filter elements that these need."""
    added = {}

    def parts(composition):
        element = elements[composition]
        for _, names in element["layout"]:
            for name in names:
                for part in parts(name) if is_merge(elements[name]) else [name]:
                    # These have no files.
                    if elements.get(part, {}).get("type") == "stack":
                        continue
                    result = part_name(composition, part)
                    if result in elements:
                        raise ValueError("There already is an element with the name " + result)
                    added[result] = {
                        "kind": "filter",
                        "type": "filter",
                        "layout": [["/", [part]]],
                        "include": element["include"],
                        "exclude": element["exclude"],
                        "include-orphans": element["include-orphans"],
                        # A compose element doesn't have those of its parts.
                        "pass-integration": False,
                        "public": element["public"] | {"integration-commands": []},
                        "sources": [],
                    }
                    yield result

    for element in elements.values():
        if element.get("type") == "build":
            element["layout"] = [
                [location, [
                    part for name in names for part in (parts(name) if is_merge(elements[name]) else [name])
                ]]
                for location, names in element["layout"]
            ]
    elements.update(added)
