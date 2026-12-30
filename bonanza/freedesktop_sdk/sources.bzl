"""Repositories with the sources of elements, in the form in which they are distributed.

These have the part of BuildStream's source plugins that downloads:

- Files with a checksum, such as archives, crates and Go modules, are downloaded by
  Bonanza itself: no command runs on a worker. Elements that use the same file share the
  download.
- Each Git commit is a repository. This is not Bazel's git_repository(), as that has the
  files of a commit without its Git repository. Projects may derive their version from
  tags, and BuildStream lets them do so.
- Each container image is a repository.

Files that are part of the project are links to these. Bonanza has builds depend on what
links refer to, not on the rest of the project.

The other part of these plugins, which combines sources into the directory that an
element gets built in, is internal/bstbuild/source.
"""

_BUILD_FILE = """\
exports_files(
    {},
    visibility = ["//visibility:public"],
)
"""

# How long to wait before trying all mirrors again. GitLab tells to wait for an hour once
# it gets too many requests. Don't: the other servers may respond before that.
_DELAYS = "5 15 30 60 60 60 120 120 240 240 600"

# A bare repository, without what is not needed and different each time.
_GIT = """\
commit=$1 depth=$2 tag=$3
shift 3
for delay in %s none; do
    for url; do
        rm -rf git
        if git init --quiet --bare git &&
            git -C git -c fetch.unpackLimit=1 fetch --quiet --no-tags "--depth=$depth" "$url" \\
                "$commit" ${tag:+"refs/tags/$tag:refs/tags/$tag"} &&
            git -C git update-ref --no-deref HEAD "$commit"; then
            rm -rf git/hooks git/FETCH_HEAD git/logs
            exit 0
        fi
    done
    [ $delay = none ] || sleep $delay
done
exit 1
""" % _DELAYS

def run_in_network(rctx, arguments, binds = []):
    """Runs a command in the rootfs that needs the network.

    Args:
      rctx: The repository context. The rule must have an attribute _enter.
      arguments: The command.
      binds: Other directories to make available.
    """
    for path in ["/etc/hosts", "/etc/resolv.conf", "/etc/ssl/certs"]:
        if rctx.path(path).exists:
            binds = binds + [path]
    result = rctx.execute(
        [rctx.path(rctx.attr._enter)] + arguments,
        environment = {"BIND": " ".join(binds)},
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to obtain {}:\n{}".format(rctx.name, result.stderr[-4000:]))

def _git_commit_impl(rctx):
    run_in_network(rctx, ["sh", "-c", _GIT, "git", rctx.attr.commit, str(rctx.attr.depth), rctx.attr.tag] + rctx.attr.urls)
    rctx.file("BUILD.bazel", _BUILD_FILE.format(repr(["git"])))

git_commit = repository_rule(
    implementation = _git_commit_impl,
    doc = "A commit, as the bare Git repository git.",
    attrs = {
        "commit": attr.string(mandatory = True),
        "depth": attr.int(default = 1, doc = "How many commits to obtain, including this one."),
        "tag": attr.string(doc = "A tag to obtain as well."),
        "urls": attr.string_list(mandatory = True, doc = "Mirrors, in the order in which to try them."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _container_image_impl(rctx):
    program = rctx.path(rctx.attr._program)
    run_in_network(rctx, [program, rctx.attr.registry, rctx.attr.image, rctx.attr.digest, "image"], [str(program.dirname)])
    rctx.file("BUILD.bazel", _BUILD_FILE.format(repr(["image"])))

container_image = repository_rule(
    implementation = _container_image_impl,
    doc = """The layers of a container image, as image/0, image/1, etc.

Registries want a token, also for public images. Bonanza can't obtain one by itself yet,
so this uses a program.""",
    attrs = {
        "digest": attr.string(mandatory = True),
        "image": attr.string(mandatory = True),
        "registry": attr.string(mandatory = True, doc = "The URL of the registry."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
        "_program": attr.label(default = "@converter_tools//:bin/fetch-container-image"),
    },
)

def _name(prefix, parts):
    # Repository names only permit some characters.
    text = "_".join([str(p) for p in parts if p])
    return prefix + "".join([c if c.isalnum() or c in "-._" else "_" for c in text.elems()])

def _local_files(source):
    """Returns a file in the repository that has the files of a project, and the directory of these."""
    if source.get("junction"):
        return Label("@bst_elements//:elements.json"), "junctions/" + source["junction"]
    return Label("@bst_project//:BUILD.bazel"), "project"

def _is_local(source):
    return "path" in source and "urls" not in source

def _repository(source):
    """Returns the name of the repository that a source has for itself, if any, and its directory."""
    if source.get("commit"):
        depth = source.get("depth") or 0
        return _name("git_", [source["commit"], source.get("tag"), depth]), "git"
    if source["kind"] == "docker":
        return _name("image_", [source["digest"].removeprefix("sha256:")]), "image"
    return None, None

def _downloads(sources):
    # All sources with the directory they get. A source can consist of several.
    result = []
    for i, source in enumerate(sources):
        if source.get("unsupported") or source.get("no_ref"):
            # Only the elements that have these can't be built.
            continue
        if "files" in source:
            result += [
                ("{}/{}".format(i, j), {"kind": source["kind"]} | file)
                for j, file in enumerate(source["files"])
            ]
        else:
            result.append((str(i), source))
    return result

def source_directories(rctx, base, sources):
    """Returns what an element_sources() has links to.

    Commands that can only access some directories need these as well.

    Args:
      rctx: The repository context.
      base: What labels of repositories with sources start with.
      sources: The sources of the element, in the format of resolve.py.
    Returns:
      A list of paths without duplicates.
    """
    result = {}
    for _, source in _downloads(sources):
        repository, _ = _repository(source)
        if repository:
            directory = rctx.path(Label("{}{}//:BUILD.bazel".format(base, repository))).dirname
            result[str(directory)] = None
        elif _is_local(source):
            # Don't look up the label, as that is a dependency on all files in there.
            marker, directory = _local_files(source)
            external = str(rctx.path(".")).rpartition("/")[0]
            result["{}/{}/{}".format(external, marker.repo_name, directory)] = None
    return result.keys()

def declare_sources(all_sources):
    """Declares the repositories that any element_sources() refers to.

    Args:
      all_sources: The sources of each element that has an element_sources().
    """
    declared = {}
    for sources in all_sources:
        for _, source in _downloads(sources):
            name, _ = _repository(source)
            if not name or name in declared:
                continue
            declared[name] = None
            if source.get("commit"):
                git_commit(
                    name = name,
                    commit = source["commit"],
                    depth = (source.get("depth") or 0) + 1,
                    tag = source.get("tag") or "",
                    urls = source["urls"],
                )
            else:
                container_image(
                    name = name,
                    digest = source["digest"],
                    image = source["image"],
                    registry = source["registry"],
                )

def _element_sources_impl(rctx):
    # Like those that built_element() uses, the other repositories are not visible.
    prefix = rctx.name.removesuffix(rctx.attr.own_name)
    downloads = []
    sources = json.decode(rctx.attr.sources)
    for source in sources:
        if source.get("unsupported"):
            fail("Sources of kind {} are not supported".format(source["kind"]))
        if source.get("no_ref"):
            fail("A source of kind {} has no ref, so there is no telling what it is. Run `bst source track` for this element.".format(source["kind"]))
    for directory, source in _downloads(sources):
        directory = "sources/" + directory
        repository, name = _repository(source)
        if repository:
            marker = Label("@@{}{}//:BUILD.bazel".format(prefix, repository))
            path = rctx.path(marker).dirname.get_child(name)
            rctx.symlink(path, directory + "/" + name)
        elif _is_local(source):
            marker, name = _local_files(source)
            path = rctx.path(marker).dirname
            for component in (name + "/" + source["path"]).split("/"):
                path = path.get_child(component)
            if source.get("junction") and not path.exists:
                fail("{} is part of a junction. Have BuildStream load the project as part of the build, instead of using a file with the elements.".format(source["path"]))
            rctx.symlink(path, directory + "/local")
        elif source.get("urls"):
            urls = source["urls"]
            if source["kind"] in ["cargo2", "go_mod_vendor"]:
                # Thousands of small files. The mirrors of freedesktop-sdk are on GitLab,
                # which refuses that many requests. The registries are meant for it.
                urls = reversed(urls)

            # Doesn't wait, so that all get downloaded at the same time.
            downloads.append(rctx.download(
                urls,
                directory + "/file",
                sha256 = source["sha256"],
                block = False,
            ))
    for download in downloads:
        download.wait()
    rctx.file("sources/complete", "")
    rctx.file("BUILD.bazel", _BUILD_FILE.format(repr(["sources"])))

element_sources = repository_rule(
    implementation = _element_sources_impl,
    doc = """All sources of an element.

What source <n> consists of is in sources/<n>: file, git, image or local. For those that consist
of several, such as crates, it has a directory with that for each of them.""",
    attrs = {
        "own_name": attr.string(mandatory = True, doc = "The name of this repository in the extension that declares it."),
        "sources": attr.string(mandatory = True, doc = "The sources, in the format of resolve.py."),
    },
)
