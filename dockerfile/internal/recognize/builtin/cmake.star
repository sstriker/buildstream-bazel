"""Projects that use CMake, which get converted by convert-element-cmake.

The commands still run at the time of conversion, except that CMake's build step
leaves placeholders. This includes what else moves the results to their place.
"""

_BUILD = ["cmake", "make", "ninja"]
_FILES = ["cd", "cp", "install", "ln", "mkdir", "mv", "rm"]

def recognize(commands):
    count = 0
    for i, args in enumerate(commands):
        if args[0] in _BUILD:
            count = i + 1
        elif args[0] not in _FILES:
            break
        elif count:
            count = i + 1
    if not count:
        return None
    return {
        "kind": "cmake",
        "commands": count,
        # Others only continue with an earlier one.
        "configures": bool([
            1
            for args in commands[:count]
            if args[0] == "cmake" and len(args) > 1 and
               args[1] not in ["--build", "--install", "--version", "-E", "-P"]
        ]),
    }
