# BUILD files from actions: the gap, and how Bonanza can close it

Status: implemented on a branch of a fork of Bonanza, and not proposed to Bonanza yet. See
[What exists](#what-exists).

The goal is to run one command on a BuildStream project, and to get a build in which each
library and program is a target and each file compiles by itself. An edit then repeats little, and
others who use the same cluster get cache hits. This has one gap left.

## The gap

To write the BUILD file of an element, a conversion has to run programs, such as its
`configure` script, Perl or Flex. Other elements build these programs. So:

1. a BUILD file depends on a conversion,
2. which depends on programs,
3. which are outputs of targets,
4. which BUILD files of other elements declare.

There is no cycle in that, as it ends at what the project downloads. But steps 1 and 3 are in
different phases. A repository can provide BUILD files, and only actions can use the output
of targets. Nothing leads from an action back to a repository.

Bazel can't have this, as it loads packages before it runs actions. In Bonanza, both are
values of the same graph, which evaluates what is needed when it is needed. It just has no
function for it.

Without that, each way to convert a project lacks something:

| | One command | No whole builds | A target per library | Compiles everything once |
|---|---|---|---|---|
| Repository rules that build tools as a whole (`@converted_sdk`) | yes | **no** | yes | **no** |
| Repository rules that build tools in small steps | yes | yes | yes | **no** |
| Conversions as actions (`@action_sdk`) | yes | yes | **no** | yes |
| [Stored BUILD files](conversions-as-actions.md#stored-build-files) | **no** | yes | yes |**no** |
| [This design](#labels-of-repository-rules-can-refer-to-targets) | yes | yes | yes | yes, see [Configuration](#configuration) |

## `repository_ctx.build()`

The obvious function is one for repository rules that builds targets, and returns the paths
of their outputs. It is enough, but allows far more than this needs:

- **Any target, at any moment.** Labels can be computed, for example from the output of an
  earlier call. What a repository depends on is only known once it has been evaluated.
- **Any use of the output.** A rule can run what it built, outside of any action. That makes
  repository rules a second way to write actions, without declared inputs and outputs.
- **Everywhere.** Any module that has a repository rule can make loading a package build
  something, without its users noticing.

## Labels of repository rules can refer to targets

Repository rules already have attributes that take the label of a BUILD file, or of a directory
with files. These labels can only refer to source files. Here, they can also refer to a target:

```python
http_archive(
    name = "jq",
    build_file = "@described_sdk//components/jq:build_file",
    urls = [...],
)
```

If the rule reads a label and there is no source file with that name, Bonanza builds the target,
and puts its output where the source file would be. The target must have a single output, which can
be a directory. There is no new function, and existing rules such as `http_archive()` and
`git_repository()` need no changes.

| | `build()` | A label in an attribute |
|---|---|---|
| What gets built | Whatever the function asks for | Only what attributes name |
| Known before anything runs | No | Yes, so tools can list all of these |
| Output can lead to further requests | Yes | No |
| Needs new rules | Yes | No |

Labels that a rule computes itself still refer to source files only. So do those of module
extensions: an extension gets evaluated before there are any targets, so the set of repositories
can't depend on what gets built.

### Use by conversions

`described_element()` is an action that yields a directory with all that the BUILD files of an
element get made from. The `stored_description()` of the element has a label for it:

```
sources of jq ────┐
                  ├─> conversion ─> stored_description() ─> cc_library(), cc_binary() ─> artifact of jq
artifact of flex ─┘    (action)        (repository)                 (actions)
```

The artifact of flex comes from its own converted targets, in the same way. So the program
that a conversion runs is the one that `@converted_sdk//components/flex` builds, rather than a
second one.

### Configuration

A repository is the same for all configurations, so its target needs a fixed one: that with the
default of each build setting. These defaults don't include a platform. `description_for_repository()`
therefore has a transition that sets the options that our `.bazelrc` sets. As configurations only
consist of what differs from the defaults, this is the same configuration as that of the build,
and everything compiles once. A build with other options, such as `--copt`, compiles tools once for
conversions and once for itself.

### Cycles

A repository can't depend on itself, and Bonanza reports that as a cyclic dependency. Two cases
need attention:

- **Toolchains.** Building any target that needs a toolchain first loads all packages with
  registered ones. So `toolchain()` declarations have to be in ordinary repositories. What they
  refer to only gets loaded if it is selected, so that can come from a target.
- **Compilers.** GCC needs a compiler to be converted. Projects start from one that they
  download, so each stage only depends on the one before.

### What it doesn't solve

Loading a package can still start a build. `bazel query` of a converted element runs its
conversion, and a failed action shows up as a package that can't be loaded. Repository rules
that convert already have this, as these run for the same query.

Nix has the same feature, by the name of import from derivation. It is known for making
evaluation wait for builds, so Nix has an option to disallow it, and Nixpkgs doesn't use it. A
similar flag would suit Bonanza, so that projects can rule this out.

## What exists

- **Labels that refer to targets**, on the branch `claude/targets-in-repository-rules` of
  `sstriker/bonanza`, with tests.
- **Rules that use this.** `single_build_platform` of `bst.project()` turns it on. It is off by
  default, as plain Bazel can't do it. There, `update-descriptions` stores what the actions yield,
  see [stored BUILD files](conversions-as-actions.md#stored-build-files).

In a test on one machine, a single build converts brotli (CMake) with its own converter, builds its
targets, and then converts and builds a Make project that links to it. That takes 64 s, of which part
is fetching modules, and 21 s after an edit of one source of brotli. The same works for libsrtp with
Meson.

On a cluster, one command builds the targets of `flex`, `m4` and `tar` of `bootstrap/base-sdk`, which
takes the conversions of Perl, Autoconf, Automake and Libtool as well:

| Build | Time |
|---|---|
| Nothing cached of the conversions | 920 s |
| After an edit of a function in `m4` | 96 s |
| No changes | 5 s |

Converting `flex` runs `m4` and Autoconf, so after the edit its conversion and those of Autoconf, Automake and
Libtool repeat. They yield the same files, so nothing of these gets compiled. Perl and `tar` don't
repeat anything.

`bonanza_bazel query` shows the targets of files that the same build generates, in two seconds:

```
bonanza_bazel query --output=label_kind 'kind("cc_.* rule", deps(@converted_sdk//bootstrap/base-sdk/m4))'
```

The first build did build Perl and `m4` as a whole, though nothing used that: with these builds made to
fail, all targets still build. The likely cause is that Bonanza first evaluates what a cached result
depended on the last time, and the cluster had results of conversions by repository rules. So this
would only happen once after turning on `single_build_platform`.

Limits:

- Only elements that `@described_sdk` supports: those with Autotools, CMake, Make, Meson and
  Python. Others, such as those with Cargo, still get converted by repository rules, which build
  tools as a whole.
- Elements that run what they compile during their own conversion have steps without a target. Other
  conversions use those of `@action_sdk`, so their files compile twice if they also get built as
  targets.
- The toolchain of a converted target needs its compiler when it gets loaded. Unless that is a
  download, it gets built as a whole.

## Alternatives

- **`repository_ctx.build()`**, see above.
- **`output_repository(name, target)`**, a repository that consists of the output of a target. This
  was the first version of this design. It is a new function for what labels can express, and
  can't combine a generated BUILD file with downloaded sources.
- **`map_directory()`.** Has an action per file, but no targets. It makes `@action_sdk` better,
  and doesn't close this gap.
- **Have the client download outputs**, and use stored BUILD files. This takes two commands.

## To decide

- Whether Bonanza should have a way from actions back to loading at all.
- Whether it takes a flag to allow it, or one to disallow it.
