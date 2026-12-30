# Recognizing toolchains, and having these converge

Status: proposal. This is about `bonanza/`, and tools that conversions of any project can
use. [Conversions as actions](conversions-as-actions.md) builds on it.

A project like freedesktop-sdk builds its own compilers, several times over. Elements that
do so aren't like others: what they install becomes the `cc_toolchain()` of the next ones.
Conversions have to know which elements these are, and which toolchains are the same.

## What there is

- **`derive-toolchain`** has CMake inspect a compiler, and writes a `cc_toolchain()` with its
  version, target, flags, and directories of headers and libraries.
- **`unify-toolchains`** merges such results for build types into one toolchain for each pair
  of a platform and a kit, which is a compiler. It gets the names of these pairs. It doesn't
  notice that two pairs have the same toolchain.
- **`bonanza/freedesktop_sdk/stages.bzl`** has names of elements: five that provide compilers,
  and eleven that these need. This only works for freedesktop-sdk.

The latter is also arbitrary. Elements of freedesktop-sdk have 22 different sets of those
elements in their sandboxes, for 7 compilers. For example, 183 of the 576 that use the
final GCC have GMP, as they depend on it, while that GCC works without it. The rules take
the set of the first element for each compiler.

## Recognize

Names don't tell what a toolchain is, but what runs does:

1. A dry run or recording has the path of each compiler that an element runs.
2. That compiler tells the rest: its version and target, the programs it runs (`cc1`, `as`,
   `ld`), and its directories of headers and libraries. `derive-toolchain` has a model for
   most of this. What programs need to run follows from their ELF headers.
3. The files belong to elements, which the sandbox knows. Those are the toolchain. Anything
   else in the sandbox isn't, such as GMP above.

An element that provides the compiler of another is thereby a stage, and following these
gives the entire chain, starting at the one that comes from an import.

What this needs to know differs by family: GCC, Clang, Rust and Go. That is like recognizers
for [generated code](../codegen-recognizers.md): one for each family, and none for a project.
A recognizer also knows what is special when *building* that family. GCC compiles its own
libraries with the compiler that it just built, so its build has a stage inside.

Bazel has to know toolchains before anything runs. So a tool writes them to a file, as for
`needed.json`, and the build fails if that is outdated.

## Converge

There are three ways in which toolchains can be the same, each with another answer:

| The same | Known | Answer |
| --- | --- | --- |
| Elements, at the same paths | Before the build | One `cc_toolchain()`: 22 become 7 |
| Files, from other elements | After building them | Use the first. Record it in the file, and have an action check it |
| Sources, built by another compiler | Before the build | One set of targets, with the stage as setting |

**The same files.** Actions only have the same key if the paths are the same too. Toolchains
of two stages have a repository each now, so compiling something with either is never a cache
hit, not even if both are identical. After convergence, elements of both stages use one.

GCC checks its own build this way: the compilers of the second and third stage have to be
the same. Here `bootstrap/gcc` and `gcc-base` have the same sources, prefix and `--host`, but
not the same `--build`, and one runs `autoreconf` differently. GCC includes its configure
options in some programs, so at least those differ. Whether the others do, is to be measured.

**The same sources.** This is what the `llvm` module does. It isn't only for compilers: 50
projects of freedesktop-sdk are built more than once, by 121 elements, not counting those for
i686. GCC is built 5 times, Binutils 3 times, M4 and Perl twice. One set of targets saves
conversions, not compilation: another compiler or option is another action. Options such as
the prefix differ too, so what is shared are the targets, with settings for the differences.

## Modules of the Bazel Central Registry

These should follow from the same knowledge, rather than from a list of elements. A
recognizer can offer a module for a part of a toolchain, if its version is the same and a
project allows it. This is for later, as it changes what gets built.

## Order

1. Recognize GCC from what runs, and write the file. It should find the 7 compilers above
   without names, which then can go from `stages.bzl`.
2. Compare `bootstrap/gcc` with `gcc-base` file by file, to see what convergence can give.
3. Toolchains from converted targets, with GCC's libraries as a stage.
4. Clang, Rust and Go.
