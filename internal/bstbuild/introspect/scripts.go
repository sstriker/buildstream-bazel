package introspect

import "strings"

// What build systems get replaced by. They still have to do anything else. These have the
// directory bstbuild.Tracked in place of {0}, the path of the actual program in that of
// {1}, and quoted strings in that of others.

const cargoScript = `#!/bin/sh
for argument; do
    case "$argument" in
    build|b|install)
        # Commands may continue after a failure. The first conversion counts.
        [ -e {0}/status ] && exit 113
        {0}/convert-element-cargo --cargo={1} --source-root={2} --directory="$PWD" --out-root={0}/files \
            --out-report={0}/report.json --out-failure={0}/failure.json -- "$@" 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    -*|+*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
`

const cmakeScript = `#!/bin/sh
for argument; do
    case "$argument" in
    --build) [ -e {0}/status ] && exit ;;
    --install)
        if [ -e {0}/status ]; then
            mkdir -p "${DESTDIR:?}"
            cp -a {0}/bundle/. "$DESTDIR"
            exit
        fi
        ;;
    esac
    case "$argument" in
    --build|--install|--version|--help*|--find-package|-E|-N|-P) exec {1} "$@" ;;
    esac
done
[ -e {0}/status ] && exit 113
# The converter runs CMake itself.
PATH="${PATH#{0}/bin:}"
{0}/convert-element-cmake --element-source-root={2} --bazel-package-path={3} --imports-manifest={0}/imports.json \
    --allow-cmake-version-mismatch --cmake-script-bake --detect-fused-sources --split-packages \
    --out-build={0}/files/BUILD.bazel --out-config-settings={0}/files/config/BUILD.bazel \
    --out-exports={0}/exports.json --out-failure={0}/failure.json --out-configure-log={0}/configure-log \
    --out-install-dir={0}/bundle --out-install-report={0}/bundle.json --out-not-installed={0}/not_installed.json -- "$@" 2> {0}/log
echo $? > {0}/status
cat {0}/log >&2
exit 113
`

const mesonScript = `#!/bin/sh
for argument; do
    case "$argument" in
    setup)
        [ -e {0}/status ] && exit 113
        # The converter runs Meson itself.
        PATH="${PATH#{0}/bin:}"
        {0}/convert-element-meson --element-source-root={2} --bazel-package-path={3} --imports-manifest={0}/imports.json \
            --out-build={0}/files/BUILD.bazel --out-exports={0}/exports.json --out-report={0}/report.json \
            --out-failure={0}/failure.json --out-log={0}/configure-log --out-bundle-dir={0}/bundle -- "$@" 2> {0}/log
        echo $? > {0}/status
        cat {0}/log >&2
        exit 113
        ;;
    install)
        [ -e {0}/status ] || break
        mkdir -p "${DESTDIR:?}"
        cp -a {0}/bundle/. "$DESTDIR"
        exit
        ;;
    -*) ;;
    *) break ;;
    esac
done
[ -e {0}/status ] && exit
exec {1} "$@"
`

// There is nothing to build once the project is converted.
const ninjaScript = `#!/bin/sh
[ -e {0}/status ] || exec {1} "$@"
for argument; do
    [ "$argument" = install ] && exec {0}/bin/meson install
done
exit 0
`

// Checks can use a library in a way for which it needs to be the real one.
const linkerScript = `#!/bin/sh
/usr/bin/{1} "$@" && exit
status=$?
printf '%s\n' "{2}$(/usr/bin/{1} --print-sysroot 2> /dev/null)" "$@" >> {0}/failed_links
exit $status
`

const pythonScript = `#!/bin/sh
for argument; do
    case "$argument" in
    -mbuild|build)
        # The project is the last argument.
        for directory; do
            [ "$previous" = --outdir ] && output="$directory"
            previous="$directory"
        done
        directory="$(cd "$directory" && pwd)"
        relative="${directory#{2}}"
        files={0}/files report={0}/report.json failure={0}/failure.json status={0}/status
        if [ -e $status ]; then
            # Elements may have several projects. Only the first gets converted.
            [ -e $report ] || exit 113
            files={0}/more report="$(mktemp {0}/report.XXXXXX)" failure={0}/ignored status=/dev/null
        fi
        rm -rf {0}/bundle
        {0}/convert-element-pyproject --python={1} --source-root="$directory" --imports-manifest={0}/imports.json \
            --out-build="$files$relative/BUILD.bazel" --out-report="$report" --out-wheel-dir={0}/bundle \
            --out-failure=$failure 2> {0}/log
        result=$?
        echo $result > $status
        cat {0}/log >&2
        [ $result = 0 ] || exit 113
        output="${output:-$directory/dist}"
        mkdir -p "$output" && mv {0}/bundle/*.whl "$output" && exit
        exit 113
        ;;
    -*) ;;
    *) break ;;
    esac
done
exec {1} "$@"
`

// wrapper is what takes the place of a program.
type wrapper struct {
	program, script string
}

// wrappers has these by the name of the converter.
var wrappers = map[string]wrapper{
	"convert-element-cargo":     {"cargo", cargoScript},
	"convert-element-cmake":     {"cmake", cmakeScript},
	"convert-element-meson":     {"meson", mesonScript},
	"convert-element-pyproject": {"python", pythonScript},
}

// format puts values in a script.
func format(script string, values ...string) string {
	var replacements []string
	for i, value := range values {
		replacements = append(replacements, "{"+string(rune('0'+i))+"}", value)
	}
	return strings.NewReplacer(replacements...).Replace(script)
}
