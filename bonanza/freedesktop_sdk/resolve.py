"""Writes the BuildStream elements that Bonanza should build to a lockfile.

Usage, from a checkout of freedesktop-sdk, with BuildStream 2.8's Python:

    python3 resolve.py <commit of the checkout> <output> <element>...

BuildStream itself loads the project, so that includes, options, variables and
junctions have the meaning that it gives to them. What remains is the sources to
obtain, the order in which to stage dependencies, and the commands to run.
"""

import contextlib
import io
import json
import re
import sys

from buildstream import BuildElement, Element, ScriptElement
from buildstream._frontend.app import App
from buildstream.types import _PipelineSelection, _Scope

COMMAND_GROUPS = ["configure-commands", "build-commands", "install-commands", "strip-commands"]

# The number of jobs of elements that hundreds of others wait for, so that there
# is often nothing else for a worker to do, or that would take too long. Workers
# have 16 processors. The others use as many jobs as this machine has processors,
# at most eight. Elements that use the jobserver of the worker ignore all of this,
# but the ones that build the first compilers use a version of make without support.
PARALLEL_JOBS = {
    "bootstrap/build/gcc-stage1.bst": 16,
    "bootstrap/build/gcc-stage2.bst": 16,
    "bootstrap/gcc.bst": 16,
    "bootstrap/glibc.bst": 16,
    "components/_private/gcc-base.bst": 12,
    "components/grpc.bst": 16,
    "components/linux.bst": 16,
    "components/llvm.bst": 16,
    "components/rust.bst": 16,
    "cross-compilers/gcc-i686.bst": 16,
    "extensions/platform-vaapi-intel/intel-media-driver.bst": 16,
}
JOBS_VARIABLES = ["CARGO_BUILD_JOBS", "GOMAXPROCS", "JOBS", "MAKEFLAGS", "MAXJOBS", "OMP_NUM_THREADS"]

# Workers don't store modification times. Files that the kernel evicts from its
# cache get the time that build_element.py gives to sources. If other files are
# newer, make and Cargo build them again. This makes all files equally old.
RESET_TIMES = "find /buildstream-build ! -type l -exec touch -d @946684800 {} +\n"

# Changes to commands that fail on Bonanza's workers, as regular expressions.
# Bonanza doesn't provide the logs of actions that it stops after an hour, so stop
# those that may take that long before it does.
COMMAND_CHANGES = {
    # Files of dependencies can't be made writable. This is meant for new ones.
    "components/ca-certificates.bst": [
        (r"(chmod -R u\+w /etc/pki/ca-trust/extracted)$", r"\1 || true"),
    ],
    "components/grpc.bst": [
        (r"^cmake --build ", "timeout 3000 cmake --build "),
    ],
    "components/linux.bst": [
        (r"^make PREFIX=", "timeout 2700 make PREFIX="),
    ],
    # Symlinks that have the same target also have the same inode number, for which
    # File::Find gives up. Installing them copies the files that they refer to.
    "components/po4a.bst": [
        (r"^perl Build\.PL", """for f in share/bash-completion/completions/*; do
  [ ! -L "$f" ] || cp --remove-destination "$(readlink -f "$f")" "$f"
done
perl Build.PL"""),
    ],
    "components/rust.bst": [
        (r"^python3 x\.py build", "timeout 3000 python3 x.py build"),
        (r"^(DESTDIR=\S+) python3 x\.py -j1 install",
         RESET_TIMES + r"\1 timeout 900 python3 x.py -j${MAXJOBS} install"),
    ],
    # It generates new configure scripts.
    "cross-compilers/gcc-i686.bst": [
        (r"^(if .*\n  mkdir bst_build_dir\n)", RESET_TIMES + r"\1"),
        (r"^make $", "timeout 2700 make"),
        (r"^(if .*\n  cd bst_build_dir\nfi\n)(make -j1 )", RESET_TIMES + r"\1timeout 600 \2"),
    ],
    "extensions/platform-vaapi-intel/intel-media-driver.bst": [
        (r"^cmake --build ", "timeout 3000 cmake --build "),
    ],
    # OSTree divides by the block size of the file system that the repository is on,
    # which is zero for the one of Buildbarn's workers. It only looks at the
    # repository's top-level directory, so have that on a tmpfs for the time being.
    # TODO: Remove this once workers report a block size.
    "flatpak-release-repo.bst": [
        (r"^(ostree init --repo=(\S+) .*)$", r"""\1
ostree --repo=\2 config set core.min-free-space-percent 0
mkdir \2.data
mv \2/objects \2/tmp \2.data/
top=$(mktemp -d -p /dev/shm)
cp -a \2/. $top/
ln -s \2.data/objects \2.data/tmp $top/
rm -r \2
ln -s $top \2"""),
        (r"^(flatpak build-export .* (\S+) \S+/flatpak-images-platform-codecs-extra .*)$", r"""\1
top=$(readlink \2)
rm \2 $top/objects $top/tmp
mkdir \2
cp -a $top/. \2.data/objects \2.data/tmp \2/
rm -r $top \2.data
ostree --repo=\2 config unset core.min-free-space-percent"""),
    ],
    # This changes configuration files of dependencies.
    "tests/sdk-integration.bst": [
        (r"^(\S+/freedesktop-post\.sh)$", """find /etc -type f -exec sh -c 'for f; do
  cp "$f" "$f.new" && chmod u+w "$f.new" && mv -f "$f.new" "$f" || exit
done' sh {} +
\\1"""),
    ],
}


def private(obj, cls, name):
    return getattr(obj, "_%s__%s" % (cls, name))


def urls(source, url):
    """All locations of a URL that has an alias, mirrors first."""
    alias, colon, path = url.partition(":")
    uris = source._get_project().get_alias_uris(alias, first_pass=False, tracking=False) if colon else []
    return [uri._mirror + path for uri in uris] or [url]


def escape_go(path):
    """Module proxies may not distinguish upper case from lower case."""
    return re.sub("[A-Z]", lambda m: "!" + m[0].lower(), path)


def resolve_crate(source, crate):
    result = {"name": crate.name, "version": crate.version}
    if hasattr(crate, "commit"):
        return result | {
            "urls": urls(source, crate.repo_mirrored),
            "commit": crate.commit,
            "repo": source.translate_url(crate.repo, primary=False),
            "query": crate.query or {},
        }
    url = source.url + "%s/%s-%s.crate" % (crate.name, crate.name, crate.version)
    return result | {"urls": urls(source, url), "sha256": crate.sha}


def resolve_source(source):
    kind = source.get_kind()
    result = {"kind": kind}
    if source._directory:
        result["directory"] = source._directory.strip("/")
    if kind == "docker":
        result |= {"registry": source.registry_url, "image": source.image.strip("/"), "digest": source.digest}
    elif kind == "git_repo":
        tag, depth, commit = re.fullmatch(r"(?:(.*)-(\d+)-g)?([0-9a-f]{40})", source.ref).groups()
        result |= {"urls": urls(source, source.url), "commit": commit}
        if tag:
            result |= {"tag": tag, "depth": int(depth)}
    elif kind == "git_module":
        result |= {"urls": urls(source, source.original_url), "commit": source.mirror.ref, "path": source.path}
    elif kind in ("anitya", "cpan"):
        fetcher = source.fetcher
        result |= {"urls": urls(source, fetcher.url + (fetcher.suffix or "")), "sha256": fetcher.sha256sum}
        if "/plocate-" in result["urls"][0]:
            # TODO: let build_element.py deal with archives that have no directory
            # that everything is in, the next time that all elements get built.
            result |= {"kind": "tar", "base_dir": ""}
        if getattr(source, "exclude", None):
            result["exclude"] = list(source.exclude)
    elif kind == "pypi":
        fetcher = source.fetcher
        result |= {"urls": urls(source, fetcher.url + fetcher.suffix), "sha256": fetcher.sha256sum}
    elif kind == "cargo2":
        result |= {
            "vendor_dir": source.vendor_dir,
            "registry": source.translate_url(source.url),
            "files": [resolve_crate(source, crate) for crate in source.crates],
        }
    elif kind == "go_mod_vendor":
        result["files"] = [{
            "module": m["module"],
            "version": m["version"],
            "urls": [
                # An alias may already end with a slash.
                re.sub("(?<!:)//+", "/", url)
                for url in urls(source, "%s/%s/@v/%s.zip" % (
                    source.proxy_url.rstrip("/"), escape_go(m["module"]), escape_go(m["version"])))
            ],
            "sha256": m["sha256sum"],
        } for m in source.ref]
    elif kind in ("tar", "zip", "remote"):
        result |= {"urls": urls(source, source.original_url), "sha256": source.ref}
        if kind == "remote":
            result |= {"filename": source.filename, "executable": source.executable}
        else:
            result["base_dir"] = source.base_dir
    elif kind in ("local", "patch", "patch_queue"):
        result["path"] = source.path
        if kind == "patch":
            result["strip"] = source.strip_level
    else:
        # The build fails if it gets to an element that has this.
        result["unsupported"] = True
    return result


def names(elements):
    """Elements of a junction can have the same name as those of the project."""
    # Plugins get a proxy for elements other than their own.
    return [getattr(e, "_plugin", e)._get_full_name() for e in elements]


def layout(element, locations):
    """Which elements to stage where, in the order of BuildStream."""
    if not locations:
        return [["/", names(element.dependencies())]]
    return [
        [location, names(element.dependencies([d for d, _ in locations[location]]))]
        for location in sorted(locations)
    ]


def environment(element):
    result = element.get_environment()
    jobs = PARALLEL_JOBS.get(element._get_full_name())
    if jobs:
        for name in set(JOBS_VARIABLES) & set(result):
            result[name] = re.sub(r"^(-j)?\d+$", r"\g<1>%d" % jobs, result[name])
    return result


def change_commands(name, result):
    """Applies COMMAND_CHANGES to an element."""
    lists = [result["public"]["integration-commands"], result.get("commands", [])]
    for old, new in COMMAND_CHANGES[name]:
        changes = 0
        for commands in lists:
            for i, command in enumerate(commands):
                commands[i], count = re.subn(old, new, command, flags=re.MULTILINE)
                changes += count
        if changes != 1:
            sys.exit("%s has %d commands that match %s" % (name, changes, old))


def resolve_element(element):
    kind = element.get_kind()
    result = {"kind": kind, "sources": [resolve_source(s) for s in element.sources()]}
    public = element.get_public_data("bst")
    splits = public.get_mapping("split-rules", None)
    result["public"] = {
        "integration-commands": public.get_str_list("integration-commands", []),
        "split-rules": {k: v.as_str_list() for k, v in splits.items()} if splits else {},
        "environment": environment(element),
    }
    if isinstance(element, BuildElement):
        commands = private(element, "BuildElement", "commands")
        subdir = element._command_subdir
        root = element.get_variable("build-root")
        result |= {
            "type": "build",
            "build-root": root,
            "install-root": element.get_variable("install-root"),
            "directory": "%s/%s" % (root, subdir) if subdir else root,
            "layout": layout(element, private(element, "BuildElement", "layout")),
            "commands": [c for group in COMMAND_GROUPS for c in commands[group]],
        }
        if private(element, "BuildElement", "digest_environment"):
            result["unsupported"] = "digest-environment"
    elif isinstance(element, ScriptElement):
        commands = private(element, "ScriptElement", "commands")
        result |= {
            "type": "script",
            "install-root": private(element, "ScriptElement", "install_root"),
            "directory": private(element, "ScriptElement", "cwd") or "/",
            "layout": layout(element, private(element, "ScriptElement", "layout")),
            "commands": [c for group in commands.values() for c in group],
        }
    elif kind == "import":
        result |= {"type": kind, "source": element.source, "target": element.target, "layout": []}
    elif kind == "stack":
        result |= {"type": kind, "layout": []}
    elif kind == "compose":
        result |= {
            "type": kind,
            "layout": layout(element, None),
            "include": element.include,
            "exclude": element.exclude,
            "include-orphans": element.include_orphans,
            "integrate": element.integration,
        }
    elif kind == "filter":
        result |= {
            "type": kind,
            "layout": [["/", names(element._dependencies(_Scope.BUILD, recurse=False))]],
            "include": element.include,
            "exclude": element.exclude,
            "include-orphans": element.include_orphans,
            "pass-integration": element.pass_integration,
        }
    elif kind == "flatpak_image":
        locations = private(element, "FlatpakImageElement", "layout")
        result |= {
            "type": kind,
            "layout": [[location, names(element.dependencies(locations[location]))]
                       for location in sorted(locations)],
            "directory": element.directory,
            "include": element.include,
            "exclude": element.exclude,
            "component-type": element.component_type,
            "component-ids": element.component_ids,
            "metadata": {name: dict(element.metadata[name]) for name in element.metadata.sections()},
        }
    elif kind == "collect_integration":
        result |= {
            "type": kind,
            "layout": [["/", names(e for e in element.dependencies() if e.name not in element.ignore)]],
            "path": element.script_path,
        }
    elif kind == "collect_manifest":
        # This derives from the project's files alone.
        directory = OutputDirectory()
        element.assemble(directory)
        result |= {"type": "files", "layout": [], "files": directory.files}
    elif kind == "check_forbidden":
        element.assemble(None)
        result |= {"type": "files", "layout": [], "files": {}}
    else:
        result |= {"unsupported": "elements of kind " + kind, "layout": layout(element, None)}
    return result


class OutputDirectory:
    """Stands in for the sandbox of elements that just write files."""

    def __init__(self, path="", files=None):
        self.path = path
        self.files = {} if files is None else files

    def get_virtual_directory(self):
        return self

    def open_directory(self, path, create=False):
        return OutputDirectory(self.path + path.strip("/") + "/", self.files)

    def exists(self, name):
        return self.path + name in self.files

    @contextlib.contextmanager
    def open_file(self, name, mode):
        output = io.StringIO()
        yield output
        self.files[self.path + name] = output.getvalue()


def get_public_data(element, domain):
    """Does not need the artifact, which only elements that replace the data have."""
    changed = private(element, "Element", "dynamic_public")
    return (changed or private(element, "Element", "public")).get_mapping(domain, None)


def set_public_data(element, domain, data):
    if private(element, "Element", "dynamic_public") is None:
        element._Element__dynamic_public = private(element, "Element", "public").clone()
    element._Element__dynamic_public[domain] = data


def main():
    commit, output, *targets = sys.argv[1:]
    app = App.create({
        "no_interactive": True, "colors": False, "directory": "", "config": "",
        "log_file": "", "option": "",
    })
    Element.get_public_data = get_public_data
    Element.set_public_data = set_public_data
    elements = {}
    with app.initialized():
        for element in app.stream.load_selection(targets, selection=_PipelineSelection.ALL):
            # The only junctions that contribute elements are other
            # configurations of the project itself.
            name = element._get_full_name()
            elements[name] = resolve_element(element)
            if name in COMMAND_CHANGES:
                change_commands(name, elements[name])
    # Most elements have the same ones, which make up most of the lockfile.
    shared = {"environment": [], "split-rules": []}
    for element in elements.values():
        for key, values in shared.items():
            value = element["public"][key]
            if value not in values:
                values.append(value)
            element["public"][key] = values.index(value)
    with open(output, "w", encoding="utf-8") as f:
        f.write('{"commit": %s,\n' % json.dumps(commit))
        for key, values in shared.items():
            f.write("%s: [\n%s\n],\n" % (json.dumps(key), ",\n".join(map(json.dumps, values))))
        f.write('"elements": {\n')
        f.write(",\n".join(
            "%s: %s" % (json.dumps(name), json.dumps(elements[name], sort_keys=True))
            for name in sorted(elements)
        ))
        f.write("\n}}\n")


if __name__ == "__main__":
    main()
