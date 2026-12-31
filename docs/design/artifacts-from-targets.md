# Artifacts from converted targets

Status: steps 1, 2 and 7 of the [order](#order) have been implemented, and so have 3 and 4
for elements that a dry run converts. The rest is a proposal. The implementation has only been tried on a single machine with plain Bazel, on
small elements, as have the experiments below. For how conversions work, see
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

Conversions are repository rules, and these can't depend on what targets build. That is by
design, in Bazel as well as Bonanza, and this doesn't try to change it. So A can go away
completely, B can too, and C can only get smaller.

`elements.json` and `needed.json` tell how much there is to gain. Of the 789 elements that
build something, these are built as a whole for the sake of conversions:

| | Elements |
| --- | --- |
| Before whole builds used interfaces of Autotools and Make elements | 346 |
| Now, if all of these interfaces suffice | 218 |
| If `filter` elements have an interface as well | 159 |
| If `components/os-release` isn't converted either, see step 6 | 106 |

Of the last 106, 39 are build tools that at least 30% of all elements have in their
sandbox, and 15 have no converter. On top of that come the elements that images consist
of: 411, of which 400 have a converter.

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
otherwise. That file doesn't tell about `filter` elements yet, as it predates their
interfaces.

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
the artifact once a command turns out to need it. Bonanza records that as a dependency, so
it is as precise, but only known afterwards.

The third kind is finer than an element, and the second can't be: a repository rule can
only depend on repositories. So `configure` of file depends on all of xz, even though it
only checks for a function in one library.

## Design

### 1. Filters are filesets

A `filter` element picks files of another by their path, using the split rules of that
element. So it is a fileset, and shouldn't need anything to be built, copied or run. This
is what `cmd/write-a` has in mind as well, with a label for each domain of an element.

It does get the other element built now, as a repository rule that gets the artifact. That
is a directory with the actual libraries. The interface has the same names, so:

- **In conversions**, the interface of a `filter` element is the same selection from the
  interface of the other one. This solves B.
- **In targets**, it is a selection from what `:artifact` of the other one has. As step 4
  has that as a map from paths to files, the selection happens in analysis, without any
  action. An image with only the libraries of an element doesn't build its programs.

A `filter` keeps symlinks, empty directories and, if it says so, integration commands,
which `filegroup()` can't express. `stack` elements have no files: `resolve.py` already
replaces them with what they depend on.

The same goes for a `compose` element that doesn't run integration commands: it is a
`filter` element for each of its parts. So `compositions.py` replaces it by these in the
sandbox of elements that build something. `components/os-release` has one with 125 parts as
its sandbox, of which it uses two programs. As estimated from `elements.json`, this lowers how
many elements get built as a whole:

| | Before | After |
| --- | --- | --- |
| To convert all elements | 223 | 150 |
| For the image `oci/layers/minimal` | 174 | 89 |
| Repeated by an edit in `components/glib` | 20 | 2 |
| Repeated by an edit in `components/openssl` | 79 | 33 |
| Repeated by an edit in `bootstrap/zlib-ng` | 145 | 72 |

These assume that interfaces suffice for conversions. If conversions need all that whole
builds need, the image takes 129 instead of 89.

### 2. Which target builds what

An interface lists its placeholders, with what kind of file each is. Add the label of the
target that builds it, in `targets.json`. Converters know: for CMake and Meson, it is part
of their install rules. A dry run knows which link created a file, as placeholders contain
the recipe.

For six of the seven Autotools projects that this has been tried with, each program and
library that gets installed has a target. The other is pcre2, whose libraries don't get
converted for a known reason (see `ROADMAP.md`).

Placeholders for documentation, such as manual pages that help2man writes, need a rule
that creates these. Dry runs already convert such rules if a stand-in took their place. If
there is none, the element isn't complete, and its artifact comes from a whole build.

This works for elements that a dry run converts. `:shared_<name>` of an element is always
there, next to `:library_<name>`. If there is no target for the shared library, a program
that needs it isn't the same as the original, so `targets.json` leaves that out. Python,
Perl, data and headers are in the interface already, with their contents.

Programs that get built but not installed are mostly tests. These have the tag `manual`, and
aren't part of `all_converted_targets`. `:not_installed` builds them all.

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
types and sizes of symbols. That doesn't change unless the ABI does. In the experiment,
adding an internal function changed the library, but not the list of symbols that a stub
would be made from.

### 4. What an element installs

`@bst_<element>//:artifact` provides a map from each path to what is there: a file, a
symlink, or an empty directory. Files that aren't compiled are those of the interface.
Others are the output of their target, stripped by an action of its own, the way that the
strip commands of the element do. Nothing puts these together yet. `rules_pkg` has a
provider like this, `PackageFilesInfo`, which may suffice.

If an element isn't complete, the map refers to the artifact of a whole build. So
consumers needn't know which it is, and conversion of the last element isn't a condition
for any of this to be of use.

There is no debug information, like now. Compiling with it is an option for later, for
those who want the images that have it.

`assembled_artifact()` creates that as a directory, not a map yet. In the local test of
`bonanza/`, 23 of 26 elements get their artifact this way. Of the 17 that were also built as
a whole, all have the same files, symlinks, needed libraries and exported symbols. What
isn't compiled is identical. Known differences:

- The toolchain of the test links with `-z now`, and programs have their own copy of
  variables of the C library, such as `stdout`.
- Compressed manuals have the same text, but not the same bytes.
- Paths of the build directory in `RUNPATH`, which the build of jq leaves in there, are gone.

The other three are CMake projects, or have no interface.

### 5. Integration commands

A `compose` element merges what others install, and most also run the integration commands
of these on the result. BuildStream does so one after the other, on the entire tree. There
are only 28 different ones in freedesktop-sdk:

| Kind | Commands | Number |
| --- | --- | --- |
| Create an index of files | `update-ca-trust`, `glib-compile-schemas`, `gio-querymodules`, `fc-cache`, `update-mime-database`, `gtk-query-immodules`, `gtk-update-icon-cache`, `update-desktop-database`, `install-info`, `create-cracklib-dict`, `localedef`, `ldconfig` (twice) | 13 |
| Add to `/etc/xml/catalog`, in turn | `xmlcatalog` | 5 |
| Move files, or create symlinks | Shell, for documentation, locales, Vulkan | 6 |
| Append to a file | Shell, for `/etc/gitconfig` | 1 |
| No output | `hotdoc --version`, and one that has Python read metadata | 2 |
| Compare all licenses | `fdsdk-lic-dedup` | 1 |

This is the same problem as converting an element that uses Make or scripts, so gets the
same solution: a dry run. The sources are the merged interfaces of what the `compose`
element consists of, and the integration commands take the place of the build. The shell
runs these, so conditions, loops, moves and symlinks need no special treatment. The
programs in the table are what stand-ins take the place of. `internal/recognize` has these
for Bison and the like: a function that tells which files a program would write. The
outcome is the changes to the tree, as `build-element` records them, and a rule for each
placeholder that remains.

This has been tried with the 21 commands of `sdk-image`, on a tree in which files only
have names. Moves of documentation and locales, symlinks for Vulkan, and the addition to
`/etc/gitconfig` took place, and the loop for `install-info` picked the right files. What
remained were calls of 11 programs, of which `xmlcatalog` and `install-info` add to an
existing file. (Two commands failed because of how this was tried: one needs Bash, the
other has the absolute path of its program.)

What differs from an element that gets compiled:

- **Inputs are directories.** A compiler has its input as an argument, while
  `glib-compile-schemas` lists a directory. If another element adds a schema, the rule must
  have it. So recognizers tell the pattern of what a program reads, such as
  `usr/share/glib-2.0/schemas/*.xml`, and `build-tracer` can check that this is all. With
  only these inputs, `gschemas.compiled`, `mime.cache`, `magic` and `icon-theme.cache`
  are identical to what the programs write otherwise.
- **Some add to a file**, like `xmlcatalog` and `install-info`. All commands that do so to
  the same file become a single rule, in their original order.
- **There is no recording to fall back to**, but there is something simpler: an action with
  the merged tree that runs all commands. That is always correct, and what happens now.

`ldconfig` reads each library, but only what a stub has as well. So with stubs, it only
runs again if a library gets added or has another soname. `gio-querymodules` and
`gtk-query-immodules` load theirs, so these need the actual ones.

A `compose` element then consists of the maps of its elements, without the domains that it
excludes, and the outputs of these actions. An action only puts files together if
something needs these in one place, such as `flatpak_image`.

`plan-integration` does this. A test image has 9 indexes. Of these, 8 are from the actual
programs: `ldconfig`, `xmlcatalog`, `install-info`, `update-mime-database`,
`gtk-update-icon-cache`, `update-desktop-database`, `fc-cache` and `gio-querymodules`. The
other is from a small program in place of `glib-compile-schemas`, which an element of the test
compiles. Its commands also move files, create symlinks and
append to a file. The dry run took 3 s and needed no element to be built. With the output of
the 9 actions, the image is identical to one from running all commands, also if it leaves out
domains. After an edit of a `.desktop` file and of documentation, one action ran again.

What turned out to be different from the above:

- The interfaces do have the contents of files that aren't compiled. So the repository
  has copies of what each program reads, and an edit of another file in the same
  element doesn't repeat the action.
- What a program needs to run follows from the libraries that it links to. For a script,
  it's the programs that it mentions.
- If a command changes what a program has read, a single action can't have both, and
  `unsupported.json` says so. The image then has to come from running all commands.

**This also matters to conversions.** Of 789 builds, 286 run integration commands, before
their own. These need actual programs. `needed.json` lists p11-kit for all 186 of the
elements in it that run `update-ca-trust`, and GLib for all 128 that run
`glib-compile-schemas`. Few would read the result. So have a placeholder for each output,
and only run the command if a placeholder gets used. The result is then a repository of
its own, that all sandboxes with the same inputs share, instead of each running the
command.

Leaving out the elements that these commands appear to need shortens `needed.json` from
2887 to 1705 entries. It hardly changes how many elements get built as a whole, which goes
from 106 to 103, as most are needed for another reason as well. The gain is in which
elements these builds, and `configure`, wait for and repeat with.

What takes the place of these programs isn't an input of builds and conversions, only the
list of files that it writes. Otherwise the edit of one recognizer would repeat everything.

### 6. Images as actions

`flatpak_image`, `collect_integration` and `script` elements now run as repository rules.
Run the same scripts as actions, with the maps of the elements that they consist of.
`run-in-sandbox` already does so for programs that generate code, for which it needs user
namespaces.

The same goes for elements that run commands, but don't compile anything, and that no
conversion has in its sandbox. `components/os-release` is one: it creates a few text files
with `m4` and `appstreamcli`. There is nothing to convert, yet as a repository rule it
needs these to be built as a whole, with the libraries that they use. (It took 53 elements
when it still needed all of its sandbox, see step 1.)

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
| Integration commands | All of them, for each image | Those that load the library. With a stub, that excludes `ldconfig` |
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

1. Interfaces for `filter` elements. By itself this avoids over a quarter of the whole
   builds that conversions need, and it doesn't depend on the rest. *Implemented.*
2. Placeholders for what integration commands create, in conversions. *Implemented.*
3. `targets.json`, and shared libraries for Autotools and Make elements. *Implemented.*
4. `:artifact`, with the comparison. *Implemented*, but nothing uses it yet, and the
   comparison is only a script for the local test. It hasn't run on a cluster.
5. Stubs, and have dependents link to these.
6. Shared libraries of Meson, and use those of CMake.
7. Integration commands: dry runs, with an action for each index. *Implemented*, but
   nothing uses the output before step 8. The action that runs all commands isn't there.
8. Images as actions.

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

This is about the 89 whole builds that `oci/layers/minimal` still takes. They are:

- 71 for compilers, shells and the like. The project bootstraps itself: 27 only exist to
  build others, and then there are 31 in `bootstrap` and 13 in `components`. Recordings of 64
  of these tell that this isn't because of how rules decide what is needed: with only what
  commands ran or linked to, it would be 70. Of these, 7 only strip debug information.
- 18 for Python, Rust and CMake, with what these use. Meson and its projects need Python.
  Rust and LLVM are for the `configure` step of two elements, `git` and `libglycin`.

Of the 71, 63 have a converter. They get built as a whole only because the commands of
repository rules can't use outputs of targets. If converters were actions, they could.
[Conversions as actions](conversions-as-actions.md) is a design for that, with an experiment.

**Alternatives that this doesn't choose:**

- *Repository rules that request outputs of targets.* That would solve C, but makes the
  loading phase depend on actions, which neither Bazel nor Bonanza has.
- *Keep linking statically.* Simpler, but images would differ from what the project
  describes, and any edit links all programs that use a library again.
- *Convert after assembling*, so whole builds use `:artifact`. Same as the first.
