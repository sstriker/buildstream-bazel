# Conversions as actions, with `map_directory()`

An experiment for [this design](../../../docs/design/conversions-as-actions.md), which has the
results. It converts the build of flex, and of two small projects that each need a program
from the previous one, as actions of a single build with plain Bazel 9.

    ./run.sh /tmp/new-directory

This builds everything, makes some edits to copies of the sources, and lists which actions
run after each. It needs Go, GCC, m4 and `unshare`, as actions run in a namespace of their
own. It takes about a minute. If the environment variable `FLEX` is set, that directory has
the sources of flex, instead of it being downloaded. With `GROUPS_PER_ELEMENT=8`, it compiles
each element in 8 groups instead of using `map_directory()`.

- `element.bzl`: the rule `element()`. `_run_units()` creates the actions for compiling and
  linking, and `_run_groups()` those for groups. `element_library()` is a library of an element, for other rules to depend on.
- `element.py`: the commands of all actions.
- `gen`, `prog`: the small projects. `ordinary.c` is for a `cc_binary()` that uses flex's library.

`run_bonanza.sh` creates a workspace to build the same with Bonanza, and `in_rootfs.sh` is what
its actions run in. Actions of Bonanza that fail are not stored, so an edit of `element.py` is
all it takes to try again.

Nothing else uses this.
