# Conversions as actions

Status: proposal. An [experiment](#experiment) with plain Bazel 9 works. Bonanza lacks a
feature that this needs, see [below](#what-bonanza-needs). This builds on
[artifacts from converted targets](artifacts-from-targets.md), which has the terms and
estimates that this uses.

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
there is to compile. Bazel 9 has a solution for this: `ctx.actions.map_directory()`. An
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

Actions run in the sandbox of the element, which `in_sandbox.py` creates from inputs, as
actions for generated files do now. Paths in it don't depend on where the action runs.

**A recipe uses the compiler that is in the sandbox.** So it needs no `cc_toolchain()`. That
matters for the toolchain itself: targets like `cc_library()` can't build the compiler that
they need, but these actions can use the previous one.

## Experiment

[`bonanza/experiments/map_directory`](../../bonanza/experiments/map_directory) has a rule
`element()` of 140 lines, and the commands that it runs. It uses the actual
`compiler-stand-in`, and no other part of `bonanza`. There are three elements, each of
which needs a program that the previous one builds in order to be converted:

- `flex` is the actual one, version 2.6.4, with its `configure` script and makefiles.
- `gen` has a scanner that flex generates, and links to the library of flex.
- `prog` has a file that `gen` generates.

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

The narrow action of the edited element isn't listed. So:

- **Nothing gets built as a whole**, while two of the three get converted by programs that
  come from converted targets.
- **Edits stop where outputs are the same.** With whole builds, each edit of flex would
  repeat all of it. Here, a changed message only repeats the conversions that run flex, and
  these compile nothing.
- **The result is the same.** The program flex is identical to that of an ordinary build
  with `make`, and so are both object files in its library.

`gen` and `prog` have no `configure` script, so that action does nothing for them. For an
element that does, it is most of the time that a changed tool costs.

What it showed about `map_directory()`:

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
- Headers of other elements, shared libraries, generated files as actions of their own,
  and languages other than C.
- A sandbox. It uses the compiler and tools of the machine.
- Large projects. Command lines, and the number of files in `units`, grow with the number
  of headers that each file includes. A list of headers that many files share could be a
  single entry.

## The eight that remain

The chain starts with `bootstrap/base-sdk/binary-seed`, an image with an existing compiler
and shell. These have no converter now, since they are what a `cc_toolchain()` consists of:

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

**These can be converted too.** As recipes use the compiler in the sandbox, there is no
circular dependency. Of the eight:

- *Binutils* (twice) converts without changes to the converter. A dry run of version 2.42,
  without gold and gprofng, took 28 s, most of it for `configure` scripts. It yields 374
  files to compile and 31 to link. Only 5 of these 405 had to be done during the dry run,
  for small programs that the build runs.
- *The headers of Linux* are copied by a script, which compiles hardly anything.
- *Glibc* has not been tried. Its makefiles are unusual, but use the same commands.
- *GCC* (four times) has not been tried either. It uses the compiler that it has just built
  to build its libraries, such as libgcc. In one dry run, that would compile most of it. So
  it needs two conversions: one of the compiler, and one of the libraries that runs that.
  Files that both have in common, like those that `configure` creates, are an output of
  the first.

With all of these, the only thing that isn't built from separate files is the seed.

## What this gives up

Converted targets are an output of this project in their own right: `cc_library()` and the
like, that people can read, edit and maintain. The actions above aren't targets. No other
rule can refer to a single library, and `bazel query` only shows elements.

So this doesn't replace conversions to BUILD files. Both come from the same dry run, and
an element can have both. But mixing them in one build has a limit: a repository rule can
never use what these actions build. So all elements whose conversion runs a program that
gets built have to use actions for this to be of use, which is nearly all of them.

## What Bonanza needs

`ctx.actions` in Bonanza has no `map_directory()`. As it follows Bazel, that is a missing
feature and not a decision, as far as known. Two parts of it exist: `declare_directory()`, and
taking a single file from the output directory of an action (`fileAndDependenciesCopier`).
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
  actions, which neither Bazel nor Bonanza has.
- **One action per element, with a cache of its own** for objects. The action can't be
  reproduced elsewhere from its inputs, and others don't get to use the cache.
- **Two builds**, the first of which writes the BUILD files for the second. That is how
  `cmd/write-a` works. For programs that conversions run it would take one build per level of
  the bootstrap.

## Order

1. Discuss `map_directory()` with the developers of Bonanza. Without it, the rest only
   works with Bazel.
2. With plain Bazel: have the dry run write `units` as well as BUILD files, and
   the elements of the local test use these in their own sandbox. Includes the retries for
   contents of sources.
3. Try this for the toolchain: Binutils, then glibc, then GCC in two parts.
4. `map_directory()` in Bonanza.
5. The base chain of freedesktop-sdk, which are the 71 elements above, on a cluster.
6. CMake and Meson, for Python, LLVM and the like.

## To decide

- **Whether Bonanza should get this**, and who does it.
- **Whether targets stay the default.** With actions, a build is finer than now, but what it
  consists of isn't visible as targets. The proposal is: actions for building, and BUILD
  files as an output that one can ask for.
