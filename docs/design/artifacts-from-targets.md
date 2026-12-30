# Artifacts from converted targets

Status: proposal. Nothing of this has been implemented. The experiments below took place
on a single machine, with plain Bazel. For how conversions work, see
[`bonanza/README.md`](../../bonanza/README.md#how-it-works).

The goal is that a build of a project, up to and including its images, only builds an
element as a whole if a conversion needs to run or link what it builds. Everything else
that gets compiled should come from converted targets. An edit of a C file then compiles
that file, links what has it, and puts images together again.

## Where we are

Converted targets already link to converted libraries: `@bst_components_xz//:library_lzma`
is an alias of the `cc_library()` that xz got converted to. A program that uses it builds
without xz being built as a whole. `installed_library()`, which refers to an artifact, is
only for what didn't get converted.

Elements still get built as a whole for three reasons:

| Reason | What needs it | Phase |
| --- | --- | --- |
| A. Images consist of artifacts, and these only come from whole builds | `compose`, `flatpak_image`, `script` and so on, so all that end up in an image | Could be actions |
| B. `filter` elements have no interface, so what these pick files from gets built | Conversions, and whole builds, that have one in their sandbox | Conversion |
| C. A command runs a program, or links to a library | `configure` scripts that check for functions, code generators, elements without a converter | Conversion |

Conversions are repository rules, and these can't depend on what targets build. That is
by design, in Bazel as well as Bonanza, and this doesn't try to change it. So A can go
away completely, B can too, and C can only get smaller.

`elements.json` and `needed.json` tell how much there is to gain. Of the 789 elements that
build something, these are built as a whole for the sake of conversions:

| | Elements |
| --- | --- |
| Before whole builds used interfaces of Autotools and Make elements | 346 |
| Now, if all of these interfaces suffice | 218 |
| If `filter` elements have an interface as well | 159 |
| If `components/os-release` isn't converted either, see step 5 | 106 |

Of the last 106, 39 are build tools that at least 30% of all elements have in their
sandbox, and 15 have no converter. On top of that come the elements that images consist of: 411,
of which 400 have a converter.

For a single edit, this is how many whole builds it can repeat at most, for conversions
only. If the result of one is the same as before, those that depend on it don't repeat:

| Edit in | BuildStream | Now | With interfaces of `filter` elements | Without `os-release` |
| --- | --- | --- | --- | --- |
| `components/xz` | 110 | 13 | 3 | 3 |
| `components/libdrm` | 33 | 3 | 0 | 0 |
| `components/glib` | 129 | 41 | 19 | 1 |
| `components/zlib` | 520 | 117 | 67 | 30 |
| `components/openssl` | 536 | 121 | 71 | 33 |

These are estimates, which assume that interfaces suffice unless `needed.json` says
otherwise. That file doesn't tell about `filter` elements yet.

## Dependencies

Everything that is needed is a node in the graph, and every use an edge:

| Node | Has | Used by |
| --- | --- | --- |
| `interface_<element>` | Names of files, headers, `.pc` files. Placeholders for compiled code | Conversions |
| `artifact_<element>` | What a whole build installs | Conversions, for reason C |
| `@bst_<element>//:library_<name>` | One library | Targets that link to it |
| `@bst_<element>//:artifact` (new) | What the element installs, from targets | Images |

For whole builds, `needed.json` declares which edges to `artifact_<element>` there are.
For `configure`, there is no such declaration: a rule starts with interfaces, and requests
the artifact once a command turns out to need it. Bonanza records that as a dependency,
so it is as precise, but only known afterwards.

The third kind is finer than an element, and the second can't be: a repository rule can
only depend on repositories. So `configure` of file depends on all of xz, even though it
only checks for a function in one library.

## Design

### 1. Filter interfaces like artifacts

A `filter` element picks files of another by their path. That is an operation on a Merkle
tree: it takes a tree and yields a smaller one, without looking at what is in any file.
It still makes the other element get built, as the tree of an artifact has the digests of
the libraries in it. An interface is a tree too, in which these are placeholders. So the
same operation, applied to that instead, yields the interface of the `filter` element.

Of the elements in the sandbox of one that gets built, 40 are of this kind. For others
there is nothing to do:

- `stack` elements have no files. `resolve.py` already replaces them with what they
  depend on.
- Most `compose` elements aren't such an operation: 10 of 12 run integration commands of
  what they consist of, like `ldconfig`, and these do read files. The only ones in the
  sandbox of others are two binary seeds, which don't get converted, and
  `components/flatpak-minimal-image`. That one does just merge the trees of 125 elements,
  but the only one that uses it, `components/os-release`, runs programs that are in there.

This solves B. The operation doesn't need the contents of files, but a repository rule
that runs a script has its inputs downloaded to a worker anyway. If that turns out to
matter, it could create symlinks, or be something that Bonanza provides.

### 2. Which target builds what

An interface lists its placeholders, with what kind of file each is. Add the label of the
target that builds it, in `targets.json`. Converters know: for CMake and Meson, it is part
of their install rules. A dry run knows which link created a file, as placeholders contain
the recipe.

For six of the seven Autotools projects that this has been tried with, each program and
library that gets installed has a target. The other is pcre2, whose libraries don't get
converted for a known reason (see `ROADMAP.md`).

Placeholders for documentation, such as manual pages that help2man writes, need a rule
that creates these. Dry runs already convert such rules if a stand-in took their place.
If there is none, the element isn't complete, and its artifact comes from a whole build.

### 3. Libraries as they get installed

Elements install shared libraries, while targets are static. `convert-element-cmake`
already has `--emit-shared-libraries`, which adds a `cc_shared_library()` with the soname
and version script of the original. Do the same in the other converters. Their
`cc_library()` stays, as the one that has the objects.

By hand, that works for xz. Linking the objects of the converted target took 0.04 s, with
the flags of the original:

- It has the same soname, needs the same libraries, and exports the same 155 functions and
  versions. The one that xz installs also uses `__memcpy_chk` and `__memset_chk`, so flags
  for fortification differ. That may be because this used the compiler of the machine
  instead of that of freedesktop-sdk.
- `xz`, as built by its own build system, works with it.

**What dependents link to.** This changes from a static library to a shared one, as in the
original. That way there is one copy of GLib's global variables in a process, plugins
work, and code of xz isn't part of its dependents. For an edit in xz not to link these
again, their link actions get a stub as input: a library with only the names, versions,
types and sizes of symbols. That doesn't change unless the ABI does.
In the experiment, adding an internal function changed the library, but not the list of
symbols that a stub would be made from.

### 4. Assembling the artifact

`@bst_<element>//:artifact` is a directory in the same format as that of
`artifact_<element>`: `files`, `tree.json` with links and empty directories, and
`public.json`. Separate actions create it:

1. Strip each program and library, the way that the strip commands of the element do.
2. Copy the interface, and replace each placeholder with the output of its target.

If an element isn't complete, `:artifact` is an alias for the one from a whole build. So
consumers needn't know which it is, and conversion of the last element isn't a condition
for any of this to be of use.

There is no debug information, like now. Compiling with it is an option for later, for
those who want the images that have it.

### 5. Images as actions

`compose`, `flatpak_image`, `collect_integration`, `script` and `filter` elements now run
as repository rules. Run the same scripts as actions, with `:artifact` of the elements
that they consist of. `in_sandbox.py` already does so for programs that generate code, for
which it needs user namespaces.

The same goes for elements that run commands, but don't compile anything, and that no
conversion has in its sandbox. `components/os-release` is one: it creates a few text files
with `m4` and `appstreamcli`. There is nothing to convert, yet as a repository rule it
causes 53 elements to be built as a whole. As an action, it uses their `:artifact`.

Repository rules for these remain for where a conversion has one in its sandbox and needs
more than its interface. Only what gets requested is evaluated.

This solves A.

### What an edit does then

For an edit of a function in xz, with an image as what gets built:

| Step | Now | Then |
| --- | --- | --- |
| Convert xz | Nothing if narrowing leaves out the contents of the file, or else a dry run | Same |
| Compile xz | One file, and all of it as part of a whole build | One file |
| Elements that link to xz | Whole build of all, as the image has these | None |
| Conversions that link to xz | `configure` of file, and the like | Same |
| Images | Put together again | Same, as actions |

## Verification

Building an element as a whole just to compare it would undo what this is for. So, as with
interfaces, comparing is a separate target, for use when changing a converter or adding a
project. It compares `:artifact` to `artifact_<element>`: names, modes and links, contents
of what isn't compiled, and of programs and libraries the soname, needed libraries, and
exported symbols with versions. Code won't be identical.

Tests that a project has are a better check of whether it works, but not all elements run
these. An image that boots, or an application that starts in a Flatpak runtime, is the
end-to-end test.

## Order

1. Interfaces for `filter` elements. By itself this
   avoids over a quarter of the whole builds that conversions need, and it doesn't depend on the rest.
2. `targets.json`, and shared libraries for Autotools and Make elements.
3. `:artifact`, with the comparison. Try this for the 12 projects of the dry runs.
4. Stubs, and have dependents link to these.
5. Shared libraries of Meson, and use those of CMake.
6. Images as actions.

All but the last can be developed on a single machine. Whether `cc_shared_library()` and
directories as outputs work in Bonanza has to be tried on a cluster, as does the size of
images as inputs of an action.

## To decide

**Tools that conversions run.** Most of what remains is the bootstrap, and tools like
Python, CMake and flex with the libraries that they use. An edit in zlib rebuilds these,
although it is very unlikely to change what they output. Bazel would call them tools of
the *exec* configuration. They could come from a pinned earlier build of the same project,
as the harvester does for a system that already exists:

- An edit in zlib would then repeat no whole builds for the sake of conversions, instead
  of at least 30. Zlib and its dependents still get built from the edited sources.
- Conversions don't notice if an edit changes what a tool does, until the pin is updated.
  BuildStream would rebuild everything in that case, so this is a deviation.

It would have to be a choice of the user, for iterating on an edit, and not the default.
The design doesn't depend on it.

**Alternatives that this doesn't choose:**

- *Repository rules that request outputs of targets.* That would solve C, but makes the
  loading phase depend on actions, which neither Bazel nor Bonanza has.
- *Keep linking statically.* Simpler, but images would differ from what the project
  describes, and any edit links all programs that use a library again.
- *Convert after assembling*, so whole builds use `:artifact`. Same as the first.
