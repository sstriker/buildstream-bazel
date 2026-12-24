"""Downloads the sources of an element: fetch.py <sources.json> <output directory>

Runs inside of the rootfs. Everything stays in the form in which it is
distributed, as source <n> of the list below <output directory>/<n>. Files that
a worker unpacks count towards its limit on the size of an action's outputs.
"""

import concurrent.futures
import hashlib
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


def log(message):
    print(message, file=sys.stderr, flush=True)


def attempt(urls, function):
    """Tries mirrors in order, and all of them again if the network is flaky."""
    # GitLab tells to wait for an hour once it gets too many requests. Don't: the
    # other servers may respond before that.
    for delay in (5, 15, 30, 60, 60, 60, 120, 120, 240, 240, 600, None):
        for url in urls:
            try:
                return function(url)
            except (OSError, ValueError, subprocess.CalledProcessError) as e:
                log("%s: %s" % (url, e))
        if delay:
            time.sleep(delay)
    sys.exit("Failed to download " + urls[0])


def download(output, sha256, headers=None):
    def run(url):
        digest = hashlib.sha256()
        request = urllib.request.Request(url)
        for name, value in (headers or {}).items():
            # Not sent to the hosts that the server redirects to.
            request.add_unredirected_header(name, value)
        with urllib.request.urlopen(request, timeout=60) as response, open(output, "wb") as f:
            while chunk := response.read(1 << 20):
                digest.update(chunk)
                f.write(chunk)
        if digest.hexdigest() != sha256:
            raise ValueError("SHA-256 is %s instead of %s" % (digest.hexdigest(), sha256))
    return run


def git(output, commit, tag=None, depth=0):
    """A bare repository, as some projects derive their version from its tags."""
    def run(url):
        subprocess.run(["rm", "-rf", output], check=True)
        subprocess.run(["git", "init", "--quiet", "--bare", output], check=True)
        refs = [commit]
        if tag:
            refs.append("refs/tags/%s:refs/tags/%s" % (tag, tag))
        subprocess.run(
            ["git", "-C", output, "-c", "fetch.unpackLimit=1", "fetch", "--quiet", "--no-tags", "--depth=%d" % (depth + 1), url] + refs,
            check=True)
        subprocess.run(["git", "-C", output, "update-ref", "--no-deref", "HEAD", commit], check=True)
        # Not needed, and different each time.
        subprocess.run(["rm", "-rf", output + "/hooks", output + "/FETCH_HEAD", output + "/logs"], check=True)
    return run


def docker(source, output):
    """The layers of an image, as 0, 1, ..."""
    registry, image, digest = source["registry"], source["image"], source["digest"]
    url = "%s/v2/%s/manifests/%s" % (registry, image, digest)
    accept = "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"
    headers = {"Accept": accept}
    try:
        urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=60).close()
    except urllib.error.HTTPError as e:
        # The server says where to obtain a token, even for public images.
        scheme, _, parameters = e.headers.get("WWW-Authenticate", "").partition(" ")
        if e.code != 401 or scheme != "Bearer":
            raise
        fields = dict(p.split("=", 1) for p in parameters.split(","))
        fields = {k.strip(): v.strip('"') for k, v in fields.items()}
        query = urllib.parse.urlencode({
            "service": fields["service"], "scope": "repository:%s:pull" % image})
        with urllib.request.urlopen(fields["realm"] + "?" + query, timeout=60) as response:
            headers["Authorization"] = "Bearer " + json.load(response)["token"]
    manifest = output + "/manifest.json"
    attempt([url], download(manifest, digest.removeprefix("sha256:"), headers))
    with open(manifest, encoding="utf-8") as f:
        layers = json.load(f)["layers"]
    for i, layer in enumerate(layers):
        attempt(
            ["%s/v2/%s/blobs/%s" % (registry, image, layer["digest"])],
            download("%s/%d" % (output, i), layer["digest"].removeprefix("sha256:"), headers))


def fetch(source, output):
    os.makedirs(output)
    if source.get("unsupported"):
        sys.exit("Sources of kind %s are not supported" % source["kind"])
    elif source.get("kind") == "docker":
        docker(source, output)
    elif "files" in source:
        # Crates and Go modules: thousands of small files. The mirrors of
        # freedesktop-sdk are on GitLab, which refuses that many requests. The
        # registries are meant for it.
        for file in source["files"]:
            file["urls"].reverse()
        with concurrent.futures.ThreadPoolExecutor(16) as executor:
            for _ in executor.map(
                    fetch, source["files"], ["%s/%d" % (output, i) for i in range(len(source["files"]))]):
                pass
    elif "commit" in source:
        attempt(source["urls"], git(
            output + "/git", source["commit"], source.get("tag"), source.get("depth", 0)))
    elif "urls" in source:
        attempt(source["urls"], download(output + "/file", source["sha256"]))


def main():
    with open(sys.argv[1], encoding="utf-8") as f:
        sources = json.load(f)
    for i, source in enumerate(sources):
        fetch(source, "%s/%d" % (sys.argv[2], i))


if __name__ == "__main__":
    main()
