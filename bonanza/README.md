# Converting and building projects with Bonanza

This converts the projects of the [survey corpus](../docs/survey-corpus.md) and
builds the result, in one invocation of
[Bonanza](https://github.com/bonanzabuild/bonanza):

    bonanza_bazel build @corpus_zlib//... @corpus_vtk//...

Nothing is needed locally but the client. Fetching sources, compiling the
converter, running it, and building what it writes all happens on the workers.
[`freedesktop_sdk`](freedesktop_sdk) is a separate module, that builds
freedesktop-sdk without converting it.

- `rootfs` has a rootfs with a toolchain, assembled from a snapshot of Ubuntu's
  archive. Workers do not need to provide any programs but a shell.
- `sources` downloads the sources of elements of freedesktop-sdk.
- `rules` has the rules. `corpus.project()` declares a repository whose contents
  are the converted project. `corpus.install()` builds a project with CMake
  itself, for `find_package()` of other projects to find it during conversion.
  `elements.convert()` does the same for [elements of a BuildStream
  project](#elements-of-freedesktop-sdk).
- `MODULE.bazel` lists the projects. Flags are those of
  [`scripts/build-lens`](../scripts/build-lens).
- `patches` has changes that modules in the registry need for Bonanza.

To use another cluster, replace the public key in `BUILD.bazel` by the one of
its workers.

## Status

`@corpus_<name>//...` builds for these:

| Project | Version | |
| --- | --- | --- |
| abseil | 20260107.1 |  |
| bde | 4.38.0.0 | only the package group `bsl` |
| bde-full | 4.38.0.0 | all package groups, with 1,347 test programs |
| benchmark | 1.9.4 | without tests |
| boost-core | 1.90.0 |  |
| brotli | 1.2.0 |  |
| buildbox | 1.4.8 | with its test programs; uses the converted grpc, protobuf, benchmark and nlohmann-json; without the OCI and FUSE programs |
| catch2 | 3.5.3 |  |
| cryptoauthlib | 3.8.0 |  |
| cuda-samples | 13.3 | with the CUDA toolkit 13.3.0; without `simpleCUFFT_callback` |
| curl | 8.11.1 |  |
| cutlass | 4.5.1 | only the headers |
| eigen | 3.4.1 |  |
| fmt | 11.0.2 |  |
| glm | 1.0.1 |  |
| glog | 0.7.1 |  |
| googletest | 1.17.0 |  |
| grpc | 1.80.0 | uses the converted protobuf |
| libevent | 2.1.12 |  |
| libpng | 1.6.43 |  |
| libxml2 | 2.15.3 |  |
| llvm | 20.1.8 | only the libraries of LLVM itself, for x86 |
| llvm-full | 20.1.8 | every backend and program of LLVM, Clang and LLD |
| mbedtls | 3.6.2 |  |
| nlohmann-json | 3.11.3 |  |
| openblas | 0.3.28 |  |
| openblas-clapack | 0.3.28 | LAPACK in C, without Fortran |
| protobuf | 6.31.1 |  |
| re2 | 2024-07-02 |  |
| sdl | 3.2.10 |  |
| spdlog | 1.14.1 |  |
| vtk | 9.4.2 |  |
| zlib | 1.3.1 |  |
| zstd | 1.5.7 |  |

`cutlass` and `cuda-samples` need NVIDIA's CUDA toolkit. Bonanza downloads its components:
`corpus.cuda()` puts them in one directory for CMake, and `rules_cuda` compiles with them.
Samples that need GLUT, Vulkan or other libraries that `rootfs` lacks are left out by their
own CMake files. `simpleCUFFT_callback` is left out because it links a library that has GPU
code itself, which `rules_cuda` doesn't support. Running any of the programs takes a GPU, so
they are only compiled and linked.

`scripts/run-survey-bonanza.sh` runs the [survey](../docs/survey-corpus.md#with-bonanza) for all
of these, at the same time. `@corpus_survey//print:all` is the part of it that finds out
what the converter can't express.

Targets that CMake does not build by default have the `manual` tag, so `//...`
builds what `cmake --build` would. Among those are most tests of curl.

Tests have rules as well, which `bonanza_bazel test` runs:

| Build system | What becomes a test | What doesn't |
| --- | --- | --- |
| CMake | `add_test()` of a program that it builds | Scripts |
| Meson | `test()` | |
| Cargo | What `cargo test` runs | Examples in documentation |
| Autotools, Make | Commands of `make check` or `make test` that run programs of the project | Commands that don't, unless Automake has them as tests |

Programs that run by themselves become `cc_test()`. Scripts, and commands that compare
output, need to fail, or have to start in some directory, become `command_test()`. That rule
of `rules_buildstream_bazel` runs the command in a copy of the part of the tree that it
uses:

    command_test(
        name = "compare",
        command = "./tool 5 | cmp - expected",
        data = ["t/expected"],
        directory = "t",
        programs = {":tool": "t/tool"},
    )

`refused_tests` in the report of a conversion lists the ones that there is no rule for.
With `cc_test()`, tests that look for files in the current directory fail, since that is not
where Bazel puts those of an external repository. The same goes for Rust code that uses
`CARGO_MANIFEST_DIR` while it runs, and tests that exit with status 77 to tell that they got
skipped.

## Elements of freedesktop-sdk

Every element of freedesktop-sdk has a repository that contains it in converted
form. `@converted_sdk` refers to these by the names of the elements:

    bonanza_bazel build @converted_sdk//components/openssl

This compiles OpenSSL, and all that it uses, by way of regular `cc_library()` and
`cc_binary()` targets. The files that it builds include `conversion/report.json`,
which states what got converted, and why other parts did not. `bonanza_bazel build
//smoke/elements:run` builds and runs a program that uses several elements.

To only find out whether what got converted can be loaded, use `@analyzed_sdk`
instead of `@converted_sdk`. That converts elements if needed, but compiles nothing.
Bonanza reports one error per build, so leave out what fails to find the next.

### How it works

With Bazel, [a separate project has to run the converters](../docs/architecture.md),
and [elements of which the build gets traced](../docs/design/rendezvous.md) need
that project to be built more than once. Here there is only one build graph, in
which the kind of an element determines how it gets converted.

Elements that use CMake, Meson, Cargo or Python get converted from their sources, by
asking their build system what it would do:

1. The repository `narrowed_<element>` has the sources without their code, except for
   files that the build system compiles or reads by itself. See `narrow-sources`. Should a
   converter fail, it gets another try with all code, as `complete_<element>` has.
   Some projects read their own code while they build, for example Cython.
2. The repository `introspected_<element>` runs the commands of the element, in the
   sandbox that BuildStream would use, but with a converter in place of the build
   system. Nothing gets compiled. Except for Cargo, this also yields an *interface*:
   what the element installs, in which files that need to be built are empty.
3. Other elements have that interface in their sandbox, by way of the repository
   `interface_<element>`. Few projects need more while they get configured. If one
   does, for example as it runs a program or checks that a library has a certain
   function, `introspect-element` notices that. Only then does the dependency get built.
   The same goes for commands that generate code, which run in the repository
   `sandbox_<element>`: `introspect-element` finds out which programs these use.
4. The repository `bst_<element>` adds the resulting build files to the sources.

Autotools, Make and scripts can't tell what they would do. Elements that use these get
converted from a *dry run*. That takes the same steps, with `dry-run-element` as what
`introspected_<element>` runs. It runs all commands, but nothing gets compiled:

- `compiler-stand-in` takes the place of the programs that GCC runs: `cc1` and the
  like, and `collect2`, which links. GCC itself looks for these in `COMPILER_PATH`. So
  there is no need to change `CC`, or files in the sandbox, and it doesn't matter by
  which name or path a build runs the compiler. It writes placeholders for objects,
  libraries and programs, that assemblers, archivers and `strip` can process.
- If the build runs a program that it compiled, that placeholder first compiles and
  links itself. What `configure` compiles to find out what is supported isn't replaced.
- `build-tracer` records this, and `convert-element-trace` converts the result, as it
  does for elements that were actually built. This is the same for all languages that
  GCC compiles in this way: C, C++, Objective-C and assembly that gets preprocessed.
  Compilers for others just run.
- `git-stand-in` takes the place of `git`, for all kinds of elements. A conversion only has a
  description of the Git repository if something asks a question that needs it, so other ones
  don't depend on the commit. See
  [the design](../docs/design/buildstream-project-ruleset.md#git-repositories-in-sandboxes).
- `compiler-stand-in` also takes the place of Bison, Flex, gperf, help2man and
  makeinfo. A [recognizer](../docs/codegen-recognizers.md#stand-ins-for-tools)
  states which files these would write. The result has a `genrule()` that runs the
  actual tool, so an edit of a grammar doesn't repeat the conversion. Other programs
  that generate code just run, and the conversion has what these wrote.
- Libtool is a shell script that starts about 30 processes to compile a file. `libtool.sh`
  has it start only the compiler, except for unusual options. Linking is up to Libtool.
- Data of tests and documentation is empty as well. That doesn't matter to commands
  that install it: the interface has a placeholder.
- The code of a program that the build runs isn't among the narrowed sources. The dry
  run tells which files it lacks. `kept1_<element>` has these, for `introspected1_<element>`
  to try again, and so on. The third attempt gets all code if it needs more than that. An
  edit of any other file repeats neither.
- Commands that configure run separately, as `configure` takes most of the time, while
  its result hardly ever changes. `configured_<element>` runs `configure-element`, with the
  sources of `configure_sources_<element>`. Of these only the ones that `configure`
  commonly reads have their contents. All others are a line with a marker and their
  path, which `build-tracer` notices if anything opens one. If so, it takes another
  attempt, as above. Making a copy doesn't count: the dry run fills that in. So an edit
  of a header, or of the converter, doesn't run `configure` again. If its commands build
  something as well, or change files elsewhere, the dry run runs these after all.
- The same goes for headers of other elements, by way of `configure_interface_<element>`.
  `configure_headers_<element>` has the contents of those that the scripts of the project
  mention, and of what these include. See `configure-headers`. So an edit of any other header
  doesn't run `configure` again either, unless it needs the actual library.
  [The design](../docs/design/configure-step.md) has more on this.
- A `compose` element without integration commands is the same as a `filter` element for
  each of its parts. `resolve.py` puts these in the sandbox of elements that build something
  instead, so that these only need the parts that they use.
- An element of type `filter` picks files of another by their path. Its interface is the
  same selection of the other's interface, so neither has to be built.
- Many elements have *integration commands*, for others to run on a sandbox that has
  these. Most create an index, such as `glib-compile-schemas`, and hardly any build reads
  that. `integration-stand-in` takes the place of these programs, and writes
  placeholders. If something reads one, it takes another attempt with the actual
  program. The recognizers in `internal/recognize/integration` state what each would
  write. This applies to whole builds as well.

  The repository `integration_<element>` runs `integration-stand-in`, and has a plan: a list
  of the files that each program would write. Conversions and whole builds only get that
  list, and `integration-replay` writes the same placeholders. So an edit of a recognizer
  makes new plans, but only repeats the elements whose plan changes. An element whose
  sandbox has no integration commands has no plan.
- Interfaces of elements that at least 30% of the others have in their sandbox, such as
  shells and Make, don't get used: these need to be built anyway.

To find out what makes a dry run slow, build `@profiled_sdk//components/file`, for
example. Its `profile.json` lists the programs that took the most time, how much of
that was for compiling programs of the project itself, and which sources nothing reads.
Programs that take long, and only generate code, are candidates for a recognizer.

If the commands use compiled code in ways that could affect the outcome, for example
by loading a library that the element builds, `dry-run-element` refuses to convert it.

An image is an element of type `compose`: it merges what others install, and runs their
integration commands on the result. `@integrated_sdk` has the output of these, for example
`@integrated_sdk//oci/layers/platform`. The repository `integrated_<element>` runs all commands
on interfaces, with the above stand-ins, so commands that move files or create symlinks
have done their work. For each index that is missing, `plan-integration` declares an
action. It only has the files that the program would read as input, and the elements that it
needs to run. So an edit of a `.desktop` file only repeats `update-desktop-database`.
`ldconfig` and programs that load plugins read libraries, which have to be built for these.

`@integrated_sdk//oci/layers/platform:compared` compares this to the actual image, so
builds everything that it consists of. Do so after changing a stand-in: a program that isn't
given a file may well succeed without it. For `oci/layers/minimal` without its `os-release`,
this has no differences on a cluster. At first, `ld.so.cache` had 54 libraries instead of 95,
as glibc has a directory for each architecture built in. Nothing uses these actions yet: images still
come from repository rules, that run all commands. See
[the design](../docs/design/artifacts-from-targets.md).

`@action_sdk` has elements of which conversions are actions as well, instead of repository
rules. These can run programs that other targets build, so don't need any whole builds. See
[the design](../docs/design/conversions-as-actions.md#the-rules). `bonanza_bazel test
@tested_sdk//components/xz` runs `make check` of such an element, without building all of it
again.

`@converted_sdk` can use BUILD files from such conversions, so that it doesn't need whole builds
either. There are two ways, both for elements that use Autotools, CMake, Make, Meson or Python:

- **With Bonanza, in one build.** Set `single_build_platform` of `bst.project()` to the platform
  that `.bazelrc` has. This needs a version of Bonanza in which labels of repository rules can refer
  to targets. See [the design](../docs/design/build-files-from-actions.md).
- **With Bazel, in two.** `update-descriptions` stores the BUILD files in a directory that
  `descriptions` of `bst.project()` refers to. See
  [the design](../docs/design/conversions-as-actions.md#stored-build-files).

`@assembled_sdk` has what each element installs, put together from its converted targets, for
example `@assembled_sdk//bootstrap/base-sdk/flex`. If something that an element installs has no
target, `not_built_by_targets` in `conversion/report.json` lists it, and this is the output of a
whole build instead. Images don't use this yet.

Elements that a converter refuses, which `conversion/report.json` states, need to be
built to find out how. So do the compilers themselves, which mostly use what they build:

1. The repository `built_<element>` builds the element with its own commands.
   `build-tracer` records what gets executed and read, and `build-element` stores that
   together with the files that got generated. The elements in the sandbox are
   provided by the repositories `artifact_<element>`, which only refer to the files
   that these install. Recordings can differ if an element gets built again, even if
   what it installs is identical. That doesn't affect others this way.

   Of elements that have an interface, the sandbox has that instead, unless
   `freedesktop_sdk/needed.json` lists them as needed. If a command still reads a file
   that is empty, the build starts again with the actual artifacts of what it read,
   and after that with all. That way, an edit in an element that others only have the
   interface of doesn't repeat their builds, and it needn't be built for these either.

   If the file doesn't tell about an element yet, it gets built with the artifacts of
   others, and `build-element` finds out what it uses of these. `compare-interface` then also
   checks that the interfaces of these have the same as what they install, other than
   placeholders. Neither happens for what the file does tell about. For those that it
   lists as `partly_known`, it lacks which elements that use Autotools, Make or scripts
   they need. To update it, run this in the directory `bonanza` after a build of all
   elements:

   ```sh
   go run ../cmd/update-needed freedesktop_sdk
   ```

   The key `tests` lists elements that use Autotools or Make and for which to convert tests too.
   After the dry run of the build, `make check` (or `make test`) then runs in the same way, with
   the same directories and variables. Placeholders write how something runs them rather than
   run. Programs that Make just runs become `cc_test()`, and commands that do more than that
   `command_test()`. The record of what processes did tells which files such a command needs. As
   scripts can end early if programs don't write anything, it also gets other files of the
   directory of a script, and programs that this mentions. Like with other build systems,
   `cc_test()` doesn't start in the directory of the project. Bazel gives them symlinks to
   their data, which matters to the tests of `file`, for example.

   See `internal/bstbuild/partial.go`. `@freedesktop_sdk` still builds elements with all of the
   actual artifacts, so has other repositories for elements that this applies to.
2. The repository `bst_<element>` reads that recording. It tells which files of
   which other elements were used, so only the repositories of those get
   requested. As it is not the one that builds the element, changes to the
   converter don't repeat any recordings.
3. `convert-element` applies the recorded changes to the sources, and has
   `convert-element-trace` create the build file.

Elements without any code to compile only consist of what they install. The same
goes for libraries that did not get converted: `installed_library()` provides
them to dependents, so one element that can't be converted does not affect others.

**Edits are incremental, except for elements that use a recording.** [The design](../docs/architecture.md#edit-scenarios)
has an edit of a `.c` file only compile that file. With interfaces, that is the
case: an edit of one line in `libdrm` changes neither its conversion nor that of
`libva`. On a cluster, building both takes 9 to 10 seconds after such an edit, and
7 if nothing changed. For C code of `python3-markupsafe` that is 8 seconds and 6.
Dry runs have yet to be tried on a cluster, and for elements of freedesktop-sdk. On
a single machine, they yield the same targets as actual builds for 12 projects, and
install the same files: curl, expat, file, flex, jq, libevent, libffi, lz4, ncurses,
pcre2, xz and zstd. The targets only list some more headers, as `compiler-stand-in`
ignores conditions. With Bazel in place of Bonanza, and the compiler of that machine,
these rules convert file, flex, jq and xz, and the results work. Dry runs take from 5
to about 100% of the processor time that building takes, depending on how much a build
does other than compiling. An edit of the grammar of jq leaves the narrowed sources
identical, so there is no need to convert it again, and only takes a run of Bison, a
compilation and linking. That Bonanza doesn't repeat the conversion has yet to be
confirmed on a cluster.

A new commit has the same effect, as `narrow-sources` leaves out the Git repository.
That's not possible if any of the project's build files or scripts mention Git, as
the version may depend on it. The conversion of that element then repeats, but
not those of its dependents, unless what it installs differs.

This is about code that gets compiled, including that of Cython. An edit of a
Python file changes what the element installs, so repeats the conversions of all
elements that have it in their sandbox. An edit in an element that uses a recording
repeats its build, and the conversions and builds of all of these.

### Results

All 991 elements that freedesktop-sdk's `make build` needs were attempted, on a
cluster. As these all used recordings at the time, the results are those of
`convert-element-trace`. They don't tell how the converters for CMake, Meson and
Python, and dry runs, cope with freedesktop-sdk:

| Conversion | Elements |
| --- | --- |
| Everything that the element links | 525 |
| Some of it | 40 |
| Nothing | 8 |
| There is nothing to compile, for example as it only has Python code or data | 417 |
| Not possible, as the sources of `components/libabigail` can't be downloaded | 1 |

What got converted compiles for all of these but `components/networkmanager`, for
the reason given [below](#differences-with-what-buildstream-builds), and
`components/_private/gobject-introspection-base`, because of a
[limitation of Bonanza](#differences-between-bonanza-and-bazel). That does not
mean that it works: nothing runs tests, or compares it to what BuildStream
builds. Conversions and compilations took place in groups, while the converter
was still being improved. There hasn't been a build of everything with its final
version.

What doesn't get converted:

| What | Outputs | Elements |
| --- | --- | --- |
| Rust, including what links it, such as Mesa's `rusticl` and `nvk` | 904 | 22, such as `rust`, `librsvg` and `glycin` |
| glibc: mostly shared objects that link `ld.so`, and code that the compiler gets by way of standard input | 343 | `bootstrap/glibc`, and that of i686 |
| Libraries of GCC, and programs that use these. `xgcc` compiles them, the compiler that just got built | 259 | 5 |
| Static libraries that consist of others, or of combined objects | 184 | `linux`, `u-boot-qemu`, `perf` and `bpf` |
| Assembly for NASM and the like | 50 | 10, such as `ffmpeg`, `libvpx` and `jpeg` |
| Libraries and programs that depend on others that don't convert | 49 | 10, mostly the same as the previous ones |
| Anything else, such as C++ modules in `openal` | 28 | 8 |

An output can be a program that only the element itself uses, such as a build
script of a crate.

### Compilers

freedesktop-sdk builds its compiler in stages, starting from a binary seed. An
element's stage is that of the compiler in its sandbox, and its targets use the
same one, as built by `freedesktop_sdk`. A compiler has the name of an element that uses it:

| Name | Compiler |
| --- | --- |
| `bootstrap_base-sdk_perl` | GCC 13.2.0 of the binary seed. That for i686 has the same files, but a name of its own. |
| `bootstrap_glibc` | The first cross compiler, before there is a C library |
| `bootstrap_libxcrypt` | The same with a C library, but without one for C++ |
| `bootstrap_attr`, `bootstrap_binutils` | The second cross compiler. The latter has the actual `libgcc_s` as well. |
| `components_gettext` | `bootstrap/gcc.bst` |
| `components__private_gnu-efi` | `components/gcc.bst`, which nearly all elements use |
| `…-i686_bst_bootstrap_glibc` | The first cross compiler for i686, before there is a C library |

No file has these. Once something needs to know the compiler of an element,
`inspected_compiler()` finds out by asking the compilers in its sandbox, instead of by names of
elements. `element_compiler()` then picks the name, which is that of the first element with
the same compiler. See [`docs/design/toolchains.md`](../docs/design/toolchains.md).

`@compilers_sdk//components/ninja` has what the first of these finds for an element. There is
a toolchain in `@sdk_toolchains` for each element that builds something, and an execution
platform in `stages`. Targets have the constraint of their compiler in `exec_compatible_with`,
so that a single build can use all of them. `create-toolchain` makes a compiler usable outside of
its sandbox. Only the compilers that a build needs get inspected and assembled.

To see which flags targets have, without compiling anything:

```sh
bonanza_bazel query --output=build 'kind("cc_.* rule", deps(@converted_sdk//components/libffi))'
```

### Differences with what BuildStream builds

- Libraries are static. Scripts that assign versions to symbols, and link time
  optimization, are left out.
- There is no debug information, as nothing uses it and it is most of what
  compiling creates. `--features=-no_debug_info` enables it.
- Elements that use a recording get built twice: once to find out how, and then by the
  converted targets. Changing any of their sources repeats the recording.
- Targets search the header directories that the libraries of all their
  dependencies have according to pkg-config, even if the original command did
  not. A program of NetworkManager doesn't compile because of that: it finds
  `nss.h` of NSS instead of glibc's.
- Dependents use the headers that an element installs, but programs that run
  during the build of another element are those of `freedesktop_sdk`.

## Differences between Bonanza and Bazel

The converter's output is meant for Bazel. `convert-cmake-project` adjusts it where
Bonanza differs:

- Converted projects are external repositories. Commands that refer to files by
  their path in the main repository need the path of the external one.
- `BUILD.bazel` files can be 1 MiB at most. Lists move to `.bzl` files if one is
  larger, as is the case for VTK. If that doesn't suffice, targets do as well.
- `$(GENDIR)` does not exist. `$(BINDIR)` has the same value.
- A `genrule()` that uses `$(CC)` doesn't get the files of the compiler, unless it has
  the toolchain in its `srcs`.
- `tools` of a `genrule()` have to be executable. That is why
  `components/_private/gobject-introspection-base` doesn't build: some of its
  commands load a library of the project itself.
- Workers have few programs, so commands run in the rootfs if they need others.
- C++ code cannot be compiled by aspects, which `cc_proto_library()` does.
  Projects using protobuf depend on the converted one.

## What we found out about Bonanza

From building freedesktop-sdk, first as it is and then converted. This is what
could be improved in Bonanza itself.

Missing features and bugs:

| Finding | State |
| --- | --- |
| `exec_compatible_with` of targets is ignored | Bonanza branch. Deployed |
| Errors don't show what a failed action printed | Bonanza branch. Deployed |
| Actions of a worker that disappears aren't retried | Bonanza branch. Deployed |
| Modification times of files that actions create get lost | Bonanza branch. Deployed |
| Builds fail if storage drops objects that they still need. Errors differ: "expected to exist", or "expired before renewing leases completed" | Open |
| With `--keep_going`, only a single error is reported | Open |
| If the package of a single target fails to load, nothing gets compiled, even with `--keep_going`. The build file of GCC exceeding 1 MiB kept all 991 elements from being compiled | Open. Building in groups of 50 elements, leaving out those that fail, avoids it |
| Evaluation is expensive compared to the actions: groups of 50 elements take hundreds of thousands of evaluation steps, and minutes if all actions are cached. While compiling, a `bonanza_builder` with 4 processors kept 6 workers only 20% busy | Open. The deployment uses 8 processors |
| `repository_ctx.execute()` fails if a command prints more than a megabyte, instead of omitting some of it | Open, `build-element` only provides the last part |
| Repository rules that run a command depend on all files of the repositories that they use, instead of the ones that the command looks for | Open, see below. `selected_files()` avoids it for scripts, as it is known which ones get used |
| A worker runs a single command of a repository rule at a time, no matter how many processors it has | Bonanza branch, see below. Deployed |
| If a worker fails to run a command, that gets stored as its result. Building again returns the same error, until the command changes | Bonanza branch. Deployed |
| Commands of repository rules may fail with `Failed to open stdout path "…/server_logs/stdout": file exists` | Bonanza branch. Deployed. Could be reproduced by canceling commands: the runner may still be starting one when the next one uses the same directory |
| Storage loses track of objects although it has space for them, which repeats the actions that created them. Of the 16 places at which it looks for an entry of its index, all may be taken if just 23% of the index is used, as these are not spread well | `maximumGetAttempts: 64` prevents this in a simulation. Deployed. Bonanza's hash function could be improved |
| Commands that exceed their timeout may leave processes behind on the worker | Fixed in the deployment |
| There is no way to list the failures of a build with `--keep_going` before it ends | Open |
| `bonanza_builder` crashes if the value of a key is larger than 2 MiB, instead of failing the build with an error that names the key. This happened for `oci/layers/debug` and `sdk-image`: `glob()` stores all paths in a single list, and debug information has copies of sources. That made 33,000 headers, whose paths take 2.9 MB | Open. `installed_headers` no longer has the headers that come with debug information, after which both build |
| If a task crashes its worker ten times, the error neither has the name of what it was for, nor why the worker crashed | Open. Building the elements one at a time finds it |
| The progress of builds shows "Executing action", without what the action is for. A build of 50 elements seemed to be stuck, whereas it was building Linux again | Open |
| `bonanza_bazel` may keep waiting after it lost its connection to the cluster | Open, seen once |
| Repositories with a symbolic link to `/dev/null` can't be used | Open, the conversion drops these |
| File systems of workers have a block size of zero | Open, in Buildbarn |
| Autoscaling removes workers that are still busy | Fixed in the deployment |

What takes most of the time when converting freedesktop-sdk is that commands of
repository rules don't run in parallel. Bonanza runs all of these in a directory
with the same name, so that they have stable paths, and a worker only has one
such directory. The others wait for it, and are shown as executing. That also
keeps the cluster from adding workers, as there is no queue. In a build of 27
elements, short commands waited 57 minutes for one that built LLVM, while 10 of
the 16 slots of the worker were idle. The 789 elements that run a build would do
so one by one on every worker.

The solution is to give every slot of a worker its own directory, and its own
`bb_runner` in a mount namespace in which that directory has the same path as the
others. Bonanza already supports that, except that the runners did not share a
jobserver. The branch solves this. On a machine with 4 processors, eight
repository rules that wait for 4 seconds took 8 seconds instead of 34. On the
cluster, 32 of them ran at the same time, for which it added a worker. Letting
the name of the directory depend on the repository is not an option, as
repositories may contain absolute paths of others.

What takes most of the remaining time:

- **Compilers get built one after another.** Everything else waits for the stages
  of GCC and glibc, which took more than two hours, using one or two commands at
  a time. More workers don't help here.
- **Recording what a build reads.** Tracing used to stop a process for every file
  that it opened or looked for, which made builds with many include directories
  up to 90 times slower. `build-tracer` now receives notifications for these.
- **Builds that get repeated, even if just one element has to be.** Nothing after
  it needs to be built again if it installs the same files, provided that the
  repositories of others don't depend on anything else, such as logs.

What takes time, measured with 13,455 actions on a cluster of a single machine
with 4 processors:

- **File system of workers.** Actions make 3,100 requests on average. 892 of
  these look for a file that does not exist, 179 for one that does, and 575 read.
  Reading takes 107 µs per request, and 67% of the time of all requests. It would
  help if the kernel could keep what it knows about a toolchain between actions.
- **Results that got overwritten.** The storage of the cluster, which is about 200 GB,
  replaces the oldest data. Linux had to be built again, most likely because of
  that, which took 57 minutes. Clients that gave up after 50 minutes canceled it
  each time, so it started over. Results that are expensive to create are
  treated like any others.
- **Processor time.** Bonanza takes 0.37 seconds per action: 41% for the worker,
  37% for storage, 20% for the builder, and the rest for the fetcher.
- **Changes to files that nothing reads.** A change to a toolchain compiles
  everything again, even if the files that a compiler reads remain the same. The
  same goes for commands of repository rules. Declaring what gets read is not a
  solution, as that is not known beforehand. Workers do know which files and
  directories commands read, and which ones they looked for that don't exist, so
  results could be reused based on these.
