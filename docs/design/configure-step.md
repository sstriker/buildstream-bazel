# Configuring as a step of its own

Status: implemented by `configure.py` and `configured_element()`, and tried with eight
projects on a single machine, but not on a cluster yet. The section on dependencies is a
proposal. For how conversions work, see
[`bonanza/README.md`](../../bonanza/README.md#how-it-works).

## Why

A dry run runs all commands of an element that uses Autotools, so `configure` as well.
That is what takes most of its time, and it would repeat whenever anything that the dry
run uses changes. Yet its result hardly ever does.

| Project | Dry run with `configure` (CPU s) | `configure` itself | What remains if that is cached |
| --- | --- | --- | --- |
| expat | 8.9 | 5.6, then 5.4 | 2.3 |
| jq | 18.9 | 11.6 | 4.2 |
| libevent | 22.7 | 13.2 | 6.8 |
| libffi | 9.6 | 6.8 | 1.7 |
| pcre2 | 9.1 | 4.6 | 3.0 |
| xz | 20.3 | 9.3 | 9.3 |

It is faster even if nothing is cached, as there is no need to trace `configure` with
ptrace. The exception is expat: its `configure` needs one more source than expected, so
runs twice the first time.

Making it faster in other ways gains less. With the answers to all of its questions in
`config.cache`, that of xz still takes half the time. Checks for functions and headers
of the C library, which could be shared by all elements, are only 20% of it.

## How

BuildStream has separate `configure-commands`, `build-commands`, `install-commands` and
`strip-commands`. `resolve.py` puts these in one list, and states how many of them
configure. For 410 of the 415 elements of freedesktop-sdk that run `configure`, no
command also runs Make.

1. `configure_sources_<element>` has the sources with only the contents of files that
   `configure` commonly reads, such as `*.in`, `*.am` and `*.m4`. All others, headers
   included, consist of a line with a marker and their own path.
2. `configured_<element>` runs the commands that configure, with the same interfaces of
   other elements as the dry run. It only has what these commands changed. Running it
   twice gives the same result.
3. `introspected_<element>` adds that to the narrowed sources, and runs the remaining
   commands. All files get the same modification time, so Make doesn't consider any of
   them outdated.

These are repository rules, like the other steps.

## What repeats when

| Edit | Before | Now |
| --- | --- | --- |
| Code, data of tests, documentation | Nothing | Nothing |
| Header of the project | All | All but `configure`, unless it reads that header |
| Code that the dry run turns out to need (a second or third attempt) | All | All but `configure` |
| The converter or the stand-ins | All | All but `configure` |
| The tracer, `configure.py` and what it uses | All | All |
| `configure.ac`, `Makefile.am` | All | All |
| Header that a dependency installs | All | All, see below |
| Compiler, C library | All | All |

## Risks

**Files that turn out to matter.** For the six projects that were traced (expat, flex,
jq, libevent, pcre2 and xz), `configure` reads 13 to 27 of 164 to 605 sources, and none
of these is a header. If it does read others, this has to be noticed, or the outcome
would silently be wrong. That doesn't take ptrace, which is what makes tracing slow:
`build-tracer --out-marked` receives notifications from the kernel when files get opened,
and looks for the marker. The files that it finds get added for another attempt, up to
three in total. The same goes for files that commands add something to.

Most of what a project does with such files is making a copy. `configure` of libffi copies
`src/x86/ffitarget.h` to where code includes it, for example. As the marker is followed by
the path of the original, the result tells what it is a copy of, and the dry run copies
the actual header. So an edit of that header doesn't run `configure` again either.

**Compiled code that is part of the result.** If `configure` leaves any behind that the
build uses, the dry run wouldn't have a placeholder for it. In that case the result is
`failure.json`, and the dry run runs all commands. The kernel is an example.

**Changes elsewhere.** The result only has files below the build root. If the commands
change others, the same applies. It also does if the worker doesn't support user
namespaces, as `build-tracer` can't receive notifications with proot.

## Dependencies

An edit of a header that an element installs still repeats `configure` of all that use it,
as Bonanza looks at all files that a repository rule has access to. Of 285 to 531 system
files that `configure` opens, 143 to 234 are headers, mostly of the C library.
Two ways to improve this, to be decided separately:

- Give it interfaces in which headers have no comments. That is sound, but only covers
  edits of comments.
- Only provide headers that it opens. Many projects use `pkg-config` to find a
  dependency, and then don't open any of its headers. This can work like it does for
  sources: a header consists of a marker at first, and if anything opens it, the next
  attempt has its contents. That is sound as well, without having to store a list that
  can become outdated. It costs elements that do open such headers another attempt.

The second one covers far more edits, so is preferable.

## Verification

For expat, file, flex, jq, libevent, libffi, pcre2 and xz, the element installs the same
files as an actual build does, other than documentation that is a placeholder. Build
files are the same as those of a dry run that configures by itself, except that these no
longer list headers which `configure` creates to test the compiler with, and the original
of the one that it copies for libffi. With Bazel in place of Bonanza, the rules convert
and compile file, flex, jq and xz.
