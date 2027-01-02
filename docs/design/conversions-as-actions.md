# Conversions as actions

Status: proposal. An [experiment](#experiment) with plain Bazel 9 works. It can do without
`map_directory()`, which Bonanza lacks: [groups](#without-map_directory) take its place, at
the cost of compiling somewhat more after an edit. [It works on Bonanza](#on-bonanza) as
well. This builds on [artifacts from converted targets](artifacts-from-targets.md), which
has the terms and estimates that this uses.

The goal is that programs which conversions run, such as m4, Perl and Python, come from
converted targets too. An edit of one of their files then compiles that file and links the
program. If the result of running it is the same as before, nothing else happens.

## Why actions

Conversions are repository rules, whose commands can't use what targets build. So any
program that a conversion runs has to come from a whole build, even if its element has a
converter. For the image `oci/layers/minimal`, that is the reason for nearly all whole
builds that remain:

| | Now | As actions |
| --- | --- | --- |
| Whole builds for the image, not counting Rust and what uses it | 71 | 8 |
| With those that `git` and `libglycin` need to configure | 89 | 10 |
| Repeated by an edit in `components/glib` | 2 | 0 |
| Repeated by an edit in `components/openssl` | 33 | 1 |
| Repeated by an edit in `bootstrap/zlib-ng` | 72 | 4 |

"As actions" counts elements that have no converter: 8 for
[the toolchain](#the-eight-that-remain), and Rust twice. In all of freedesktop-sdk, there is
only one more among the 789 elements that build something, which just moves files. An edit
repeats these at most, for conversions of any element. If a tool that it changes still
installs the same, they don't repeat. All of this is estimated, not measured.

## The missing link

An action has to declare its outputs before it runs, while a conversion finds out what
there is to compile. There are two solutions, which use the same conversions. One is
to have [a fixed number of groups](#without-map_directory) of what gets compiled. The other
only exists in Bazel 9: `ctx.actions.map_directory()`. An
action writes a directory, and Bazel then calls a function with the names of the files in
it, which creates further actions. That happens during execution, so the first action can
use anything that was built.

The function only gets names, not contents. So the output of a conversion has to describe
the graph with names:

```
units/compile/<id>/recipe.json           how to compile one file
units/compile/<id>/needs/sources/<path>  empty: a source or header that it reads
units/compile/<id>/needs/generated/<path>
units/programs/<name>/recipe.json        how to link it
units/programs/<name>/objects/<id>       empty: what it consists of
units/programs/<name>/needs/deps/<element>/<library>
generated/<path>                         sources that the conversion created
interface/                               headers and placeholders for other conversions
```

This is what a dry run already finds out. Its placeholders refer to a recipe with the
arguments, directory, environment and inputs of each command. So there is no need for a new
converter for elements that use Autotools, Make or scripts: the output is another way to
write down the same. Those of CMake and Meson know the same, from `compile_commands.json`
and the like.

### Without `map_directory()`

An element has a fixed number of groups, such as 8, and these actions instead of one for each
file:

| Action | Output | Repeats after |
| --- | --- | --- |
| Distribute | A directory for each group, with recipes and the files that these need | Any edit in the element. It only copies files |
| Compile a group | A directory with objects | An edit of what is in its directory |
| Link | All programs and libraries | A change of any object, or of a library that it uses |

The hash of a recipe tells which group it is in. So nothing has to be known up front: no list of
files, and no failure if that is out of date. An action that compiles a group only has the
directory of that group as an input, so the others don't repeat.

What this loses:

- **An edit compiles a group**, instead of one file: with 8 of these, on average an eighth of
  the element. An edit of a header that all files use compiles the same as before.
- **An edit links all programs of an element.** Most elements have few, but coreutils has
  a hundred. Groups can also be used here, for programs that only need libraries of others.
- **A large element needs more groups.** Rules know how many sources there are before anything
  runs, so the number can follow from that. Each group is an action, also if it is empty.
- **Less gets compiled at once**, unless the action for a group runs several compilers.

It doesn't change how many elements get built whole, or where an edit stops.

A single action per element is the same with one group. Then an edit compiles the whole
element, which is worse than what the rules do now. It does skip `configure`, and dependents
don't notice if the output is the same.

## The graph of an element

| Action | Reads | Repeats after |
| --- | --- | --- |
| Narrow | Sources | Any edit in the element. It only copies files |
| Configure | Contents of what `configure` reads, names of the rest. Interfaces, programs | An edit of `configure.ac` and the like, or another output of a tool |
| Convert | Narrowed sources, output of the previous. Interfaces, programs | An edit of `#include` directives, headers or makefiles, or another tool |
| Compile, for each file | One source, its headers | An edit of these |
| Link, for each program and library | Its objects, actual libraries | A change of these |

Other elements use the outputs in three ways, so there is a directory for each:

- `interface` for conversions. It has no compiled code.
- `programs` for conversions that run these.
- `libraries` for link actions. Conversions don't depend on them, unless a program that
  they run is linked to a shared one.

What a conversion runs is in `needed.json` already, by element. A next step is to list
programs instead, as each is a file of its own now.

Actions run in the sandbox of the element, which `run-in-sandbox` creates from inputs, as
actions for generated files do now. Paths in it don't depend on where the action runs.

## Compilers are toolchains

Each stage of the bootstrap is a `cc_toolchain()`, and what it compiles makes up the next:

| Toolchain | Its compiler | Compiles | Elements |
| --- | --- | --- | --- |
| seed | `binary-seed` | Binutils of stage 1, GCC of stages 1 and 2, tools like m4 and Perl | 29 |
| stage 1 | `bootstrap/build/gcc-stage1` | Glibc and libxcrypt | 2 |
| stage 2 | `bootstrap/build/gcc-stage2` | Most of `bootstrap`, with its Binutils and GCC | 28 |
| bootstrap | `bootstrap/gcc` | `gcc-base`, and tools like m4 and Perl again | 13 |
| sdk | `components/gcc`, from `gcc-base` | The rest of `components` | 576 |

There are toolchains like this now. `stages.bzl` tells which one an element uses, and
`sdk_toolchain()` creates them. What they consist of comes from whole builds, though. That
has to become the output of converted targets, which Bazel allows: the files of a toolchain
can be those of any target.

The compile and link actions above use the toolchain of their element, rather than the
compiler that the dry run had. `map_directory()` has a parameter for it. This way:

- An action has the compiler as input, instead of the entire sandbox.
- Someone can use another compiler, as with any other rule.
- An edit in GCC goes up through the stages, and stops at the first that comes out the same.

How to recognize toolchains without names of elements, and which are the same, is in
[a separate design](toolchains.md).

Actions that configure and convert run the compiler too, for example to check what it
supports. That is why toolchains from targets don't suffice by themselves: as long as
conversions are repository rules, these need a compiler from a whole build.

## Experiment

[`bonanza/experiments/map_directory`](../../bonanza/experiments/map_directory) has the rules
`element()` and `element_library()`, 190 lines in total, and the commands that these run.
It uses the actual `compiler-stand-in`, and no other part of `bonanza`. There are three
elements. Two of these need a program that the previous one builds in order to be
converted:

- `flex` is the actual one, version 2.6.4, with its `configure` script and makefiles.
- `gen` has a scanner that flex generates, and links to the library of flex.
- `prog` has a file that `gen` generates.

An ordinary `cc_binary()` links to the library of flex as well.

`run.sh` builds all of it, and then makes one edit after the other. These are the actions
that ran, on 4 cores:

| Edit | `flex` | `gen` | `prog` | Time |
| --- | --- | --- | --- | --- |
| None, first build | Configure, convert, compile 23, link 2 | Configure, convert, compile 3, link | Configure, convert, compile 3, link | 17.6 s |
| None, again | | | | 0.8 s |
| A comment in `gen.c` of flex | Compile 1 | | | 1.7 s |
| A message in flex | Compile 1, link | Configure, convert | | 1.4 s |
| A comment that flex writes | Compile 1, link | Configure, convert, compile 1 | | 2.1 s |
| Code that flex writes | Compile 1, link | Configure, convert, compile 1, link | Configure, convert | 2.5 s |
| The library of flex | Compile 1, link | Link | Configure, convert | 1.2 s |
| What `gen` writes | | Compile 1, link | Configure, convert, compile 1 | 1.3 s |
| A function of `prog` | | | Compile 1, link | 1.0 s |
| Data that `gen` reads | | | Convert, compile 1, link | 1.2 s |
| A header of flex | Convert, compile 21, link | Configure, convert | | 4.7 s |

The narrow action of the edited element isn't listed, and neither is the `cc_binary()`. That
gets linked again after the edit in the library of flex, and after none of the others. So:

- **Nothing gets built as a whole**, while two of the three get converted by programs that
  come from converted targets.
- **Edits stop where outputs are the same.** With whole builds, each edit of flex would
  repeat all of it. Here, a changed message only repeats the conversions that run flex, and
  these compile nothing.
- **It works with other rules.** The compiler is that of the `cc_toolchain()` which Bazel
  selects, and `element_library()` provides `CcInfo`.
- **The result is the same.** The program flex is identical to that of an ordinary build
  with `make`, and so are both object files in its library.

`gen` and `prog` have no `configure` script, so that action does nothing for them. For an
element that does, it is most of the time that a changed tool costs.

With `GROUPS_PER_ELEMENT=8`, `run.sh` uses groups. These are the times on one machine:

| Edit | `map_directory()` | 8 groups |
| --- | --- | --- |
| None, first build | 22.4 s | 25.1 s |
| None, again | 1.0 s | 1.1 s |
| A comment in `gen.c` of flex | 2.2 s | 4.3 s |
| A message in flex | 1.7 s | 2.9 s |
| A comment that flex writes | 2.5 s | 5.2 s |
| Code that flex writes | 3.0 s | 6.1 s |
| The library of flex | 1.5 s | 3.4 s |
| What `gen` writes | 1.4 s | 1.9 s |
| A function of `prog` | 1.1 s | 1.4 s |
| Data that `gen` reads | 1.2 s | 1.4 s |
| A header of flex | 5.4 s | 7.6 s |

The same elements get configured, converted, compiled and linked after each edit, and the
program flex is identical. The 23 files of flex are in groups of 1 to 5. Each action compiles
its files one after the other.

### On Bonanza

`run_bonanza.sh` creates a workspace with the same three elements, of which the actions run
in the rootfs. On a cluster, with 8 groups:

| Edit | Time |
| --- | --- |
| None, first build | 40 s, not counting the rootfs. An attempt before that failed after it had configured flex |
| None, again | 6 s |
| A comment in `gen.c` of flex | 15 s |
| A message in flex | 16 s |

Bonanza needed no changes, and the rules only one: labels can't start with `@//`. The other
difference is that workers have no namespaces and don't run actions as root. So actions get a
`/mnt` from proot, and need to make copies of their inputs writable.

### What it showed

About `map_directory()`:

- It does what this needs: actions can use single files of a directory, objects can be
  the inputs of further actions in the same call, and only actions with changed inputs run.
- `template_ctx.run()` only takes a file as `executable`, although the documentation allows
  a string. An action can't declare a directory as an output. Neither is a problem.
- It is marked as experimental, and Bazel 8 doesn't have it.

What the experiment leaves out:

- Which files a conversion needs the contents of. `scan.c` of flex is one, as the build
  creates another file from it. The rules in `bonanza/rules` find out by trying, for which
  they need several repositories per element. The same is possible with a fixed number of
  actions, each of which has the previous one's output as an input.
- Several toolchains, of which one builds the next.
- Headers of other elements, shared libraries, generated files as actions of their own,
  and languages other than C.
- A sandbox. It uses the compiler and tools of the machine.
- Large projects. Command lines, and the number of files in `units`, grow with the number
  of headers that each file includes. A list of headers that many files share could be a
  single entry.

## The eight that remain

The chain starts with `bootstrap/base-sdk/binary-seed`, an image with an existing compiler
and shell. The rules don't convert these, because of what GCC does, see below. For the
others, that is just how `is_toolchain()` in `stages.bzl` is used:

| | Element | Waits for | Elements below it that aren't one of these |
| --- | --- | --- | --- |
| 1 | `bootstrap/build/binutils-stage1` | | 10 |
| 2 | `bootstrap/build/gcc-stage1` | 1 | 14 |
| 3 | `bootstrap/linux-headers` | | 6 |
| 4 | `bootstrap/glibc` | 2, 3 | 22 |
| 5 | `bootstrap/build/gcc-stage2` | 4 | 23 |
| 6 | `bootstrap/binutils` | 5 | 28 |
| 7 | `bootstrap/gcc` | 5 | 23 |
| 8 | `components/_private/gcc-base` | 6, 7 | 62 |

They are mostly serial: 1, 2, 4, 5, 7 and 8 follow each other, with others in between, and
only 3 and 6 can run next to another. In the last full run on a cluster, which also was
busy with other elements, it took somewhat over two hours from the start of 2 to the end
of 8. Glibc and three of the four builds of GCC each took 20 to 40 minutes. The headers
only get copied.

**What repeats them.** An edit of their own sources, or one that changes what an element
below them installs. In total there are 62 such elements, all in `bootstrap` except for 11
tools like m4, Perl and Python in `components`. An edit in the other 719 elements that
build something never does. A comment in m4 doesn't either, if the program remains identical.
If it differs, all that run it get built again, up to where the output is the same. For an
element that gets converted, that costs a conversion. For these eight, it is the entire
build, which is a reason to convert them too.

**If GCC itself changes,** everything that it compiled gets compiled again. That is correct,
and no design avoids it. It does stop at the first stage whose output is the same.

**These can be converted too.** Each uses the toolchain of the stage before it, so there is no
circular dependency. Of the eight:

- *Binutils* (twice) converts without changes to the converter. A dry run of version 2.42,
  without gold and gprofng, took 28 s, most of it for `configure` scripts. It yields 374
  files to compile and 31 to link. Only 5 of these 405 had to be done during the dry run,
  for small programs that the build runs.
- *The headers of Linux* are copied by a script, which compiles hardly anything.
- *Glibc* converts as well. It builds programs that it then runs, and links in two steps.
- *GCC* (four times) uses the compiler that it has just built to build its libraries, such as
  libgcc. So it is two conversions, see [the rules](#the-rules). The first two of the four
  have been built this way.

With all of these, the only thing that isn't built from separate files is the seed.

On a cluster, everything up to the first stage of GCC takes 27 minutes if nothing is cached. The
elements before it take 9 of these. What GCC itself takes:

| | Minutes |
| --- | --- |
| Create `configure` in 20 directories, and run the one at the top | 3 |
| First dry run, up to where it takes programs that the build creates | 4 |
| Compile and link these programs | 3 |
| Second dry run, with these programs | 4.5 |
| Compile and link the rest | 1.5 |

Everything up to the second stage of GCC, without any whole builds, compared to only whole
builds. Both are a single run on the same cluster:

| | Whole builds | Converted |
| --- | --- | --- |
| Nothing is cached | 51 minutes | 67 minutes |
| After changing one line of glibc | 29 minutes | 26 minutes |
| of which glibc | 12 minutes | 2 minutes |
| of which the second stage of GCC | 17 minutes | 22 minutes |

For whole builds, the last three rows are what these elements took in the run above it.

Glibc is what this is meant for: only what the edit affects runs again. GCC isn't there yet. Its
conversions run programs that use glibc, so these run again, and they alone take the 17 minutes
that the whole build does. Compiling and linking takes another 5. So for GCC it is the
conversions that have to get faster, or not run again if only the code of a library changed.

These tables are from before two changes that are about that. They have yet to run on a cluster:

- The second dry run continues where the first stopped. For a GCC like that of the first stage,
  on a machine with 4 cores, it takes 42 seconds instead of 243. What it finds is identical, and
  so is the resulting compiler.
- Configuring the second stage and its first dry run no longer have the code of glibc as input.

## Which targets there are

Targets have to be known in the loading phase, before anything runs. A conversion only runs
later, so it can't create a `cc_library()` for each library that it finds. This is a matter of
when names are known, and not of how things get built:

- **Libraries and programs that an element installs can be targets.** Their names hardly ever
  change, so the build can have a list, like `needed.json`. Each entry becomes an
  `element_library()`: a target with `CcInfo`, that rules like `cc_binary()` can depend on
  like on any `cc_library()`, and that takes just this library from the output. If the list
  is out of date, the build says so.
- **What is internal to an element can't.** There is no target for a library that only its own
  programs use, or for a single object. The actions are there, but `bazel query` doesn't
  show them, while `bazel aquery` only does after a build.
- **BUILD files remain an output.** The dry run that yields `units` also yields these, for
  who wants to maintain a project with Bazel from then on. That is a goal of its own.

To have actual `cc_library()` targets, their BUILD files have to be known before. So these
get [stored like a lock file](#stored-build-files), and a tool updates them.

A repository rule can never use what these actions build. So all elements whose conversion
runs a program that gets built have to use actions for this to be of use, which is nearly
all of them.

## What Bonanza needs

For groups, nothing: [the experiment](#on-bonanza) works.

`map_directory()` would make edits cheaper, as each compiles one file. `ctx.actions` in
Bonanza doesn't have it. As it follows Bazel, that is a missing feature and not a decision,
as far as known. Two parts of it exist: `declare_directory()`, and taking a single file from the output directory of an action (`fileAndDependenciesCopier`).
What is missing:

1. A way to declare it. `ConfiguredTarget` has the actions of a target. This is one that
   refers to a Starlark function, instead of to a command.
2. A computation that calls the function. Its key is the action. It depends on the input
   directories, and its value has actions and outputs, like that of `ConfiguredTarget`.
3. `TargetAction` finds an action by its identifier in `ConfiguredTarget`. For actions that a
   function created, it has to look in the value of 2.
4. The output directory is the outputs of all these together. For a file in it, only the
   action that creates it should be needed.

This fits how Bonanza evaluates: a computation can request others at any time, so an
expansion during execution is nothing special. If a conversion runs again and only one
recipe changes, 2 repeats, but each action that is the same is found in the cache.

Because it is useful to anyone who uses Bazel 9, and changes what a target can consist of,
this should first be discussed with those who develop Bonanza.

## Alternatives

- **Pinned tools**, as in
  [artifacts from converted targets](artifacts-from-targets.md#to-decide). This needs nothing
  from Bonanza, and conversions could remain repository rules. But an edit of a tool has no
  effect until the pin is updated. It is a choice for someone who iterates on an edit, and
  can be there sooner.
- **Repository rules that request outputs of targets.** Makes the loading phase depend on
  actions, which neither Bazel nor Bonanza has. [BUILD files from actions](build-files-from-actions.md)
  describes a limited form of this for Bonanza.
- **One action per element, with a cache of its own** for objects. The action can't be
  reproduced elsewhere from its inputs, and others don't get to use the cache.
- **Two builds**, the first of which writes the BUILD files for the second. That is how
  `cmd/write-a` works. For programs that conversions run it would take one build per level of
  the bootstrap.

## Order

1. Run the experiment with groups on Bonanza. Done.
2. With plain Bazel: have the dry run write `units` instead of BUILD files, and rules that
   use these. Done, see [the rules](#the-rules).
3. Try this for toolchains: Binutils, then glibc, then GCC in two stages. Each toolchain
   consists of what the previous one compiled.
4. The base chain of freedesktop-sdk, which are the 71 elements above, on a cluster. This also
   tells what groups cost for large elements, and so whether `map_directory()` is worth it.
5. CMake and Meson, for Python, LLVM and the like.

## The rules

`bonanza/rules/element_actions.bzl` has these. The repository `@action_sdk` has a package for
each element, such as `@action_sdk//components/libpng`, that builds its artifact. It covers
elements that import files, and those whose commands run Autotools, Cargo, CMake, Make,
Meson, Python or scripts.

| Action | What it does | Command |
| --- | --- | --- |
| Narrow | Stages the sources, with all or some of their contents | `narrow-sources` |
| Plan | Tells which files integration commands create | `convert-in-steps attempt` |
| Configure, 3 times | Runs the commands that configure the element | the same |
| Convert, 4 times, or 12 for `runs_programs` | Runs all others, with a stand-in for the compiler | the same |
| Provide, before each but the first of these | Copies what earlier attempts asked for | `convert-in-steps provide` |
| Interface | Copies what others use of the last attempt | `convert-in-steps interface` |
| Distribute, Compile, Libraries, Link | See [groups](#without-map_directory) | `build-units` |
| Collect, Crates, 8 rounds of each | The same for Rust, see below | `build-units` |

**Attempts.** An action can't ask for more inputs while it runs. So a conversion that turns
out to need something writes what that is, and the next attempt gets it. Provide has all that
could be asked for as input: it repeats often, but what uses its output doesn't. Once an
attempt succeeds, those that follow do nothing. Programs can run others, each of which takes
another attempt. From the third one on, a source that is needed brings along the others of its
directory for the same language, as GCC compiles dozens of programs that generate code. If the last one is reached, it gets the artifacts of all dependencies. The
element then gets converted again after more edits than necessary.

**Sources that are known to be needed.** The key `sources` of `needed.json` has those of which
conversions need the contents, by element. Names like `gcc/*.cc` stand for all files of a
directory with that extension. `narrow-sources` leaves these as they are, so the first attempt
has them. An element that isn't in there takes more attempts, and so does one that needs others
since. The result is the same. This is worth it for elements that compile many programs and run
these. An edit of a source in the list repeats the conversion, so it only has those that something
did read, and not the others that attempts bring along. To update it, run this in the directory `bonanza`, which builds that element:

```sh
go run ../cmd/update-needed -sources bootstrap/build/gcc-stage1.bst freedesktop_sdk
```

This also updates `configure_sources`, which is the same for the commands that configure the
element. It prints after which attempts it took another one, and what these asked for. It also prints
what took long, as Bonanza doesn't show the messages of actions that succeed.

A build can't return files to clients of Bonanza. So this builds the target of the element in
`@requested_sdk`, which always fails with an error that has the list. If `needed` doesn't have
the element yet, this adds the artifacts that its conversion needed as well.

**Tests.** The repository `@tested_sdk` has a test for each of these elements that compiles
something, such as `@tested_sdk//components/xz`. It is another repository so that a build of
all elements doesn't compile what only tests need. What files an element consists of isn't
known in the loading phase, so this has one test for all that an element has:

- A conversion like the ones above runs `make check` after the build, or `make test`. Programs
  are placeholders, so this only tells what gets built for it.
- Compile and Link create the programs and shared libraries of the build tree. Objects that the
  element itself has as well don't get compiled again. In the tree, objects are empty.
- The test runs the same command in the sandbox of the element, where the tree has its original
  path. Files got modified in the same order, and what depends on the output of a placeholder
  isn't there. So Make only runs what tests. With CMake and Meson, this is `ctest` and
  `meson test --no-rebuild`.

Scripts and anything else that a project has thus run as they do in an actual build. Tests that
compile something themselves work too, unless they link objects of the project. See
`internal/bstbuild/builttree`.

**Artifacts.** Conversions use interfaces, so don't wait for others to compile. If one needs an
actual artifact, for example to run a program, there are two cases. If `needed.json` has the
element, only what it lists is an input, and the build fails if that isn't enough. Otherwise
Provide waits for all artifacts. So a project without that file can be built, but less of it
at the same time.

Of what an element needs, some may only be for the second of its conversions. The key
`needed_later` lists these, and `update-needed -sources` finds them. The other steps then get
just their interfaces. GCC links its libraries with glibc, for example, but runs on that of the
seed. So an edit of a function in glibc doesn't repeat how GCC gets configured, or which programs
it builds and runs.

**CMake, Meson and Python.** These have converters that ask the build system what it would
build, and read `build.ninja` without running Ninja. They create targets, so this is what
[BUILD files from actions](#stored-build-files) use. `@action_sdk` has no targets, and just needs to
know what to compile and link. So there, and for an element that its converter refuses, there is a
dry run of Ninja, as for Make.
Both change the RPATH of files while they install these. Placeholders therefore have it as
well, and Link does the same to the actual files.

**Compilers.** Compile and link actions don't have the whole sandbox of an element as input,
only its compiler. The key `compilers` of `needed.json` has the elements that each compiler
consists of. An element uses the last one that is in its sandbox. Without that key, these
actions get the whole sandbox, so repeat more often. The key `rust_compilers` is the same for
elements that use Cargo, in addition to the compiler that links.

**Crates.** Cargo runs a stand-in for `rustc` in the dry run, by way of `RUSTC_WRAPPER`. Two
things differ from C:

- *A crate needs others to be compiled first*, as opposed to a source file. How many depend on
  each other in turn isn't known up front, so there are 8 rounds. Collect gives each group of a
  round what it needs of earlier ones. If there are more levels, groups of the last round
  compile several crates in turn. If there are fewer, the other actions have nothing to do.
- *The compiler tells which files a crate consists of.* So all files of its package are an
  input, other than those of tests and examples, and what its code includes from elsewhere.

Build scripts have to run for Cargo to tell what to compile. The dry run compiles these, along
with what they use.

**Libraries that a build loads.** A build can load a module that it just built, as Perl does
for its documentation. The placeholder for a library depends on a file that doesn't exist.
`build-tracer` has the stand-in compile the actual library when something opens that file.

**Elements that run what they build.** Small programs, such as ones that generate code, get
compiled in passing by the conversion. GCC however builds a compiler, and compiles its
libraries with that. The key `runs_programs` lists such elements. These have two conversions:

1. The first one goes on without the compiler for as far as it can. Programs that it needs
   and that consist of many files, and all else that got linked by then, become an artifact
   that isn't part of the element. The same actions compile and link it: Distribute,
   Compile, Libraries and Link.
2. The second one runs these programs. What it finds to compile and link refers to them, so
   nothing gets compiled twice. It starts with all that the first one asked for, and continues
   where that stopped.

To continue, the second one needs the files that the first one wrote, with the times that Make
compares. The first one also must not have drawn conclusions from a program that wasn't there: a
`configure` script would find that the compiler doesn't work. So rather than fail, the stand-in
ends the command of Make that runs such a program. Make then deletes its targets, and runs it
again the next time. All of this is in an archive, which is 53 MB for GCC. The second conversion
runs all commands from the beginning in these cases:

- Something other than a command of Make needs such a program, or the function `shell` does.
- Commands change files outside of the directory of the build and that of what gets installed.
- It turns out that Make didn't run a command again that the first conversion stopped.
- There are more than two conversions, which `program_rounds` tells. That is the case for glibc.

Compiling what the second one found takes more than that compiler: GCC runs an assembler that
another element provides. The key `compilers` tells what each compiler consists of, so those
actions have the ones of these that the element depends on in their sandbox as well.

**Elements that inspect what they build.** The GNU C library asks the linker which of its
objects the loader of programs needs, and compiles those once more with other options. It also
asks `objdump` which functions are there but do nothing, and lists these in a header. GCC does
something like that with `nm`. Placeholders can't tell any of this, so the first conversion
asks for these objects, or for what the linker writes, and goes on as if there is nothing
in them. The second conversion gets these. So such elements are in `runs_programs` as well.

It usually only gets an outline of an object: another object with the same sections and symbols,
but without what is in these, and without most addresses and sizes. That is enough to list
names with `objdump -h`, `nm` or `readelf -s`. Most edits of a source keep these names, so the
outline stays the same and the second conversion doesn't repeat. With an option that needs
more, like `objdump -d` or `nm -n`, it gets the actual objects. The limitation is that a build
which does something with the numbers of `nm` or `objdump -h` for an object gets wrong ones.

A build can use what the linker writes to select what it compiles next. The C library does, so
its first conversion doesn't get to most files. The key `program_rounds` has the number of
conversions that find out what is needed, if that isn't one. Each has what earlier ones asked
for, and nothing gets compiled twice.

That only works if each conversion refers to a file in the same way. A parallel build doesn't do
everything in the same order: one may write a header while it compiles files that could include
that. So which headers exist isn't part of what identifies how a file gets compiled, and neither
is the language of messages.

The stand-in takes the place of these tools only there. It doesn't ask about programs and
libraries, as builds just check these.

Code can import modules of C++, like one file of libstdc++ does. The recipe of a file then has
those of the modules that it imports, and a compile action first compiles these. So that happens
once more than in an ordinary build, but there are no outputs that depend on how a compiler
stores modules.

The key `groups` has the number of compile actions of an element, if that isn't 8.

**Elements that have BUILD files.** An element of the kind `bazel` or `bonanza` doesn't get
converted: its sources have a `BUILD.bazel` that tells how to build it. This is for projects that
use Bazel already, and for ones that are more work to convert than to describe. The target with
the name of the element tells what it installs, by way of `rules_pkg`:

```starlark
pkg_files(
    name = "include",
    srcs = ["nat.h"],
    prefix = "usr/include",
)

pkg_files(
    name = "lib",
    srcs = [":libnat.so.1"],
    attributes = pkg_attributes(mode = "0755"),
    prefix = "usr/lib/x86_64-linux-gnu",
)

pkg_filegroup(
    name = "nat",
    srcs = [
        ":include",
        ":lib",
    ],
    visibility = ["//visibility:public"],
)
```

Others get an interface like that of any element, so don't wait for the library. In a local test, an
edit of its code compiles and links it, and links what uses it. Nothing gets converted. These files
can load rules of modules that `bonanza/rules` depends on, and refer to artifacts in `@action_sdk`.
What doesn't work yet:

- They compile with the registered C++ toolchain, rather than the compiler that the project
  builds. So this can't replace the elements of GCC and glibc yet.
- `@converted_sdk` has no such elements, nor ones that depend on these.
- BuildStream needs a plugin for the kind to load the project, which doesn't exist yet.

**No fallback.** If an element can't be converted, the build fails and tells why. It doesn't
silently build the element as a whole.

In a local test with 28 elements, among which flex, xz, jq, file, brotli (CMake), libsrtp
(CMake, and Meson with link-time optimization) and a workspace of five crates that use 17
others, all artifacts are identical to those of whole
builds. This is what repeats after an edit in xz:

| Edit | In xz | In `file`, which runs a program that uses the library | In others that link it |
| --- | --- | --- | --- |
| A comment at the end of a file | 1 of 8 groups | | |
| Code, or its columns, which are in debug information | 1 of 8 groups, link | Configure, convert, link | Link |
| A public header | Convert, compile all, link | The same, and the group that uses it | The same |

An edit in a crate of the workspace compiles that one and the two that use it.

## Stored BUILD files

`@converted_sdk` has a target for each library and program, and compiles each file by
itself, but its repository rules need whole builds of what conversions run. `@action_sdk` needs
none, but has no such targets. Storing what the conversions of the latter find gives both:

1. `update-descriptions <directory> components/jq` builds `@described_sdk//components/jq` and
   all that it depends on. These are conversions as actions, that yield BUILD files instead
   of `units`. It copies these to the directory, which the attribute `descriptions` of
   `bst.project()` refers to.
2. `@converted_sdk//components/jq` uses what is there, and doesn't convert these elements.

| What changed | What happens |
|---|---|
| Code of an element | This compiles the file, and links what has it. |
| Anything that its conversion depends on, like a makefile | Loading it fails, until the tool has run again. |
| The converter, or headers of other elements | `@described_sdk//components/jq:current` fails. |

The second compares a digest of the sources without their code. A dependency can't do that, as
BUILD files get read before any action runs. The third is an ordinary target with the stored
files and the conversion as its inputs, so belongs in what continuous integration builds.

So far this is an experiment with plain Bazel, on a project with eight small elements that
use Autotools or Make, such as jq, xz and file:

| | Conversions by repository rules | Stored | `@action_sdk` |
|---|---|---|---|
| Whole builds | 4 | 0 | 0 |
| Targets per library and program | yes | yes | no |
| After an edit of one file of xz | 13 processes, 2.3 s | 13 processes, 1.8 s | 52 processes, 22 s |

Elements that use CMake, Meson or Python get described by their own converter, in the same actions.
For the seven in the local test, which include brotli, libsrtp and MarkupSafe, the output is the
same as that of repository rules. None of these runs Ninja. If the converter refuses an element, or
can't tell what it installs, further actions do a dry run for its interface. Otherwise these do
nothing.

The BUILD files of the first two are the same. To update all eight takes 70 to 90 s if
nothing is cached, 45 s after an edit of a makefile of xz, and 3 s if nothing changed. What is
left:

- **Bonanza.** The tool makes this take two builds, so it isn't meant for Bonanza, which can use
  the output of these conversions in the same build. See
  [BUILD files from actions](build-files-from-actions.md).
- **Compilers.** `sdk_toolchain()` is a repository rule that needs the whole build of a compiler.
  The ones of `@action_sdk` have to be usable as toolchains of these targets.
- **Cargo.** Its converter has yet to get such an action.
- **Size.** What a build generates without a rule for it is stored as it is, which takes 17 MB
  for file.
- What [differs from BuildStream](../../bonanza/README.md#differences-with-what-buildstream-builds)
  in `@converted_sdk`, like static libraries, still does.

## What the Bazel Central Registry has

Looked up on 2026-12-30:

- **GCC and glibc: no modules that build these.** `gcc_toolchain` downloads a compiler.
- **`llvm`** builds Clang in stages, each with the previous one as `cc_toolchain`. It has one
  set of targets, and a transition that sets the stage. That suits what several stages build
  from the same sources, such as the libraries of GCC. It links to stubs of glibc.
- **`binutils`, `gmp`, `mpfr`, `mpc`, `isl`, `m4`, `bison`, `sed`, `bash`, `coreutils`** and
  more do build from source, with a target for each library and an action per file. Of the 59
  elements in `bootstrap` that build something, 29 have a module by that name. Most have the
  same version, as GMP 6.3.0 and M4 1.4.21 do. Flex, xz and elfutils don't.
- **`rules_cc_autoconf`** does what `configure` does as an action for each check, using the
  selected `cc_toolchain`. It has a converter from `configure.ac` and `Makefile.am`, which
  asks a person about what it can't translate. For GCC, glibc and Binutils it only converts
  the configuration.

M4 built here with Bazel 9.4: 41 s for 1893 checks and 344 compilations, including programs
that the build itself uses. Binutils wasn't tried, as its sources can't be downloaded here.

A module has its `BUILD` files already, so it needs neither a dry run nor `map_directory()`.
What it builds isn't what the element declares, though: options, patches and installed files
can differ. [Recognizing toolchains](toolchains.md) has where modules could fit in.

## To decide

- **Whether Bonanza should get `map_directory()`.** It isn't needed to start.
- **Whether modules of the Bazel Central Registry may replace parts of toolchains.**
- **Where the list of libraries and programs comes from.** The proposal is a file that a tool
  updates, as for `needed.json`.
