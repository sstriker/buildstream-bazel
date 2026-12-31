# A ruleset for any BuildStream project

Status: partly implemented. The extension `bst` of
[`bonanza/freedesktop_sdk/project.bzl`](../../bonanza/freedesktop_sdk/project.bzl) loads a
project. None of this has run on a cluster yet, only with Bazel.

The goal is a ruleset for Bonanza that starts with a repository rule, which gets a
BuildStream project. After that, `build //...` converts and builds all of its elements.
Nobody runs a tool first, and nothing that a tool writes is checked in.

```starlark
bazel_dep(name = "rules_buildstream")

bst = use_extension("@rules_buildstream//:extensions.bzl", "bst")
bst.project(name = "sdk", url = "https://…", commit = "…")
use_repo(bst, "sdk")
```

A `BUILD` file with a macro of `@sdk` declares an alias for each element, which is what
has `//...` cover them. A project that has its own `MODULE.bazel` refers to its own
directory instead of a URL.

## What there is

In [`bonanza/`](../../bonanza/README.md), elements are repositories that get evaluated once
something needs them, which obtain sources, convert, and fall back to the commands of the
element. The name of the module is still that of freedesktop-sdk. What a person still runs is
`update_needed.py`, which writes `needed.json`. That is about earlier builds: without it, builds
only take longer.

`resolve.py` runs as part of the build, unless `bst.project()` has its output already.
freedesktop-sdk still has that, so that a new cluster doesn't start with loading it.

## Loading the project

A repository rule runs the loader and has `elements.json` as its output. The extension that
declares repositories reads that. It only depends on files of the project that BuildStream
loads, not on the ones that elements have as a source.

Two loaders are possible:

1. **BuildStream itself**, like `resolve.py` does now. Includes, options, variables and
   junctions then have their actual meaning. Projects can have plugins, which are written in
   Python: freedesktop-sdk has its own, and gets others by way of junctions.
2. **A loader in Go.** `cmd/write-a` has part of one: it composes YAML files, and knows
   variables and a number of conditions. It rejects dependencies by way of a junction, and
   can't run plugins, so each kind needs an implementation of ours.

The first is what there is. It works for all projects, and tells what the second has to
yield: `elements.json` of freedesktop-sdk has 991 elements to compare with. The second is
worth it once it equals that. A project with plugins that it doesn't know can keep using
the first.

`buildstream.json` lists what gets downloaded: BuildStream, what it needs, and the plugins
that other projects get with `pip`. Loading freedesktop-sdk takes 11 seconds, and has the
same output as before. As it gets its plugins by way of junctions, BuildStream downloads
these itself, so the command uses the network. The commits and checksums of junctions are
part of the project, so what it obtains is fixed.

Not every project needs the files of its junctions afterwards. If an element of a junction
has a local source, the loader copies that, unless the junction is a part of the project.

## Sources

BuildStream has plugins for sources. Each does two things: it downloads something, and puts
that in the directory where an element gets built. The first part has equivalents, in
[`sources.bzl`](../../bonanza/freedesktop_sdk/sources.bzl):

| Kinds | Obtained with |
| --- | --- |
| `tar`, `zip`, `remote`, `pypi`, `cpan`, `cargo2`, `go_mod_vendor` and others that have a checksum | `repository_ctx.download()` |
| `git_repo`, `git_module` | A repository for each commit, that runs `git` |
| `docker` | A repository for each image, that runs `fetch-container-image` |
| `local`, `patch`, `patch_queue` | A symlink to the file or directory of the project |

- For a file with a checksum, no command runs on a worker. Bonanza has a fetcher for that, and
  its result only depends on the URLs and the checksum. The elements of freedesktop-sdk
  refer to 4812 of such files, of which 2721 are different. Adding a source to an element
  only downloads that one.
- Bonanza has no equivalent for Git: Bazel's `git_repository()` runs `git`, and deletes the
  repository afterwards. Projects may derive their version from tags, so that is needed
  here. `git_commit()` keeps it. Elements that use the same commit share it.
- Registries want a token for images. A change to Bonanza's fetcher that obtains these is
  under way, which makes the program unnecessary.

The second part is specific to BuildStream. It is in Go, in `internal/bstbuild/source`. A
project that has plugins of its own can add a program `stage-<kind>`, like those that exist
for `cargo2` and `go_mod_vendor`.

## Compilers

A compiler gets discovered once something uses it, like everything else. That needs some
care, as Bazel and Bonanza read all registered `toolchain()` targets before they choose one.
But these are just declarations: a name, constraints, and the label of the actual compiler.
Nothing evaluates that label, until a target chooses the toolchain. So what has to be known
up front is which names there can be, not what they stand for.

**The names are those of elements.** The project gives these, without building anything. There
is a declaration for each element that builds something, and a platform with its constraint.
Most of them never get used.

**The compiler of an element is a repository.** `inspected_compiler()` finds out what it is,
by asking the compiler in the sandbox. Only what that consists of has to be built.
`element_compiler()` gives it the name of the first element that has the same one, and
conversions put a constraint with that name in `BUILD` files. So elements with the same
compiler share a toolchain, which has that compiler assembled once something gets compiled.
[Recognizing toolchains](toolchains.md#what-the-rules-use) has the details.

To find out:

- What 789 declarations and platforms cost. Elements have 509 different sandboxes, so there
  could be fewer.
- What it costs to inspect the sandbox of each element. A file with all compilers took 15 of
  these, but had to be updated by hand.

## Git repositories in sandboxes

BuildStream's `git_repo` source puts a Git repository in the sandbox, for `git describe` and
`git log -1`. Any edit is another commit, so a conversion that has the repository as an input
runs again for each. Few need it: of the 643 elements of freedesktop-sdk that have a Git source,
86 have the program `git` in their sandbox.

So conversions get an empty directory `.git`, as scripts look for it, and
[`git-stand-in`](../../cmd/git-stand-in/main.go) takes the place of `git`. What that has to
answer questions comes in steps, each of which is a repository of its own:

| If something asks | The conversion gets | It runs again for |
|---|---|---|
| Nothing, or only if there are changes | An empty `.git` | No commit, unless files that it uses differ |
| For a version, commit, date or list of files | `git_description_<element>`: a file with all commits, tags and names of files | Each commit |
| Anything else | `git_repository_<element>`, and the actual `git` | Each commit |

To not have to start over, elements that have `git` get the second one right away if their
sources mention Git.

- **There are never any changes.** BuildStream applies patches and creates files, which the
  actual `git` tells about, so versions of whole builds can end in `-dirty`.
- **It fails for what it doesn't know**, including options, and logs the question. That is why the
  last step exists. It never guesses.
- **Git remains necessary to download a commit**, as that is what verifies it.

To find out what to answer, 77 of the 80 elements whose builds open `git` were built with a program
that logs what they ask it, as far as that works outside of their own sandbox: 13 asked nothing, and
many builds ended early for lack of dependencies. It then asked both the actual `git` and
`git-stand-in`. Of 3034 questions, 3029 had the same answer. For four of the others there were
changes, in jq and skopeo. The last one is `git describe --contains` in libpulse, which takes the
third step.

Whole builds still have the repository, and so do recordings. Elements that BuildStream builds
the same way should have the same output, including for questions that nothing has asked yet.

## What is specific to a project

`bst.project()` and `bst.element()` in
[`MODULE.bazel`](../../bonanza/freedesktop_sdk/MODULE.bazel) have all of it:

- The flags of compilers aren't there, as these are in the environment of elements. Those
  that most elements have are what toolchains use.
- The Rust compiler is the name of an element, and those of what it needs. A recognizer,
  like GCC and Clang have, would make that unnecessary.
- The number of jobs, and changes of commands, are optional.
- `needed.json` is optional as well. So is telling which elements to build whole, as they use
  what they build: a conversion finds out, but only once it has tried.

## Go instead of Python

The other tools of this repository are in Go. `bonanza/` had 7500 lines of Python, without unit
tests. Whole builds are in Go now, as `build-element` and `build-image`. Port the rest as
well:

- Conversions no longer need the Python of `ubuntu_rootfs`, so that a new version of that
  doesn't repeat all of them.
- What the scripts have in common with Go programs, such as reading what `build-tracer`
  writes, exists once.
- `go test` and the linters cover it.

What stays in Python:

- `resolve.py`, for as long as BuildStream loads the project.
- `backend.py` of `convert-element-pyproject`, as it calls the build backend of a project,
  inside of the Python that the project uses.

**Many small programs, instead of one.** Each program is an input of everything that it
builds. In one program, an edit of any part would repeat all builds. Now, each repository
only has the modules that it uses. The equivalent is a program for each of these, that
imports as little as possible. `integration-replay` is an example. The binary only changes
if a package that it imports does.

**The order matters**, as replacing a script repeats what it has built:

| Step | Lines of Python | Repeats |
| --- | --- | --- |
| 1. Conversions: `introspect`, `dry_run`, `configure`, `narrow`, `integration`, `convert_element` and others | 4400 | Conversions, but only targets whose `BUILD` files change |
| 2. The scripts that people run, and those of the root file system | 600 | Nothing |

Until then, `build_element.py`, `partial_build.py`, `namespaces.py`, `record.py`, `images.py` and
`interfaces.py` have parts of `internal/bstbuild` as well, as conversions use these. A
change of one has to be made in both.

Each program has to yield the same as the script that it replaces. For conversions, that is
the output for real elements of freedesktop-sdk.

## Steps

1. Try all of this on a cluster, with a small set of elements. After that, have
   freedesktop-sdk load without its `elements.json`.
2. Port conversions to Go.
3. Give the rules a module of their own, `rules_buildstream`, apart from the settings of
   freedesktop-sdk.
4. Consider the loader in Go.

A project of eight elements builds with Bazel, without anything but `bst.project()`. It has a
junction, a patch, a library with a filter, a program that uses it and an image. Neither the
library nor the program gets built whole, and they get compiled by the project's own compiler.
