"""Names of repositories with converted elements."""

def repository_name(element):
    """Returns the name of the repository of an element."""
    name = element.removesuffix(".bst")
    for character in ["/", ":", "+", "."]:
        name = name.replace(character, "_")
    return "bst_" + name
