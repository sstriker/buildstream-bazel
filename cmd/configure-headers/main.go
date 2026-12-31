// Command configure-headers has configure-element not depend on headers of other
// elements that it doesn't open.
//
//	configure-headers omit <name> <interface> <output>
//	configure-headers select <output> <sources> <previous> <needed> [<name>=<interface>...]
//
// The first form copies what configure-element uses of an interface, which
// internal/bstbuild/introspect describes. Its headers and documentation consist of a
// marker, like sources do: see internal/bstbuild/narrow. The marker is followed by
// //<name>//<path>, in which the path is relative to the root.
//
// The second one writes the actual headers that configure-element replaces these with. It
// starts with the ones that the project's configure script mentions, and those that these
// include in turn. If that needs others nevertheless, the next attempt has them in
// addition: <previous> is what this wrote before, and <needed> lists what was missing.
// Either can be empty.
//
// This uses all headers, so it runs for any edit of one. As opposed to that,
// configure-element only runs again if one of the selected headers changes. The output has
// the files, and index.json with the name of each after the marker.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	omitted = patterns.Full(`usr/(?:lib/.*/)?include/.+|usr/lib/.*\.h|usr/share/(?:doc|gtk-doc|help|info|locale|man)/.+`)
	// checks matches what tells which headers get looked for.
	checks    = patterns.Full(`configure|configure\.(?:ac|in)|.*\.m4|Makefile\.PL`)
	mentioned = regexp.MustCompile(`[\w+./-]+\.h(?:h|pp|xx)?\b`)
	module    = regexp.MustCompile(`/pkgconfig/[^/]+\.pc\z`)
)

func markerName(name, file string) string {
	return "//" + name + "//" + file
}

func isEmpty(name string) (bool, error) {
	info, err := os.Stat(name)
	return err == nil && info.Size() == 0, err
}

func omit(name, directory, output string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	for _, file := range []string{"placeholders.json", "public.json", "tree.json", "uses.json"} {
		if err := files.CopyContents(directory+"/"+file, output+"/"+file); err != nil {
			return err
		}
	}
	paths, err := (&artifact.Artifact{Path: directory}).Files()
	if err != nil {
		return err
	}
	for _, file := range paths {
		source, target := directory+"/files/"+file, output+"/files/"+file
		// Those that are empty are placeholders already.
		empty, err := isEmpty(source)
		if err != nil {
			return err
		}
		if !omitted.MatchString(file) || empty || strings.Contains(file, "\n") {
			err = files.Copy(source, target)
		} else {
			err = errors.Join(
				os.MkdirAll(path.Dir(target), 0o755),
				os.WriteFile(target, []byte(artifact.Marker+markerName(name, file)+"\n"), 0o644))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type header struct {
	path, full string
}

// headers are those of interfaces.
type headers struct {
	// files has where each path is, and names what follows the marker.
	files map[string]string
	names map[string]header
	// roots has the directories that compilers look in by themselves, or that pkg-config lists.
	roots map[string]bool
}

func newHeaders(interfaces []string) (*headers, error) {
	h := &headers{map[string]string{}, map[string]header{}, map[string]bool{"usr/include": true, "usr/include/x86_64-linux-gnu": true}}
	for _, argument := range interfaces {
		name, directory, _ := strings.Cut(argument, "=")
		paths, err := (&artifact.Artifact{Path: directory}).Files()
		if err != nil {
			return nil, err
		}
		for _, file := range paths {
			full := directory + "/files/" + file
			if omitted.MatchString(file) {
				h.files[file] = full
				h.names[markerName(name, file)] = header{file, full}
			} else if module.MatchString(file) {
				data, err := os.ReadFile(full)
				if err != nil {
					return nil, err
				}
				for _, root := range patterns.IncludeDirectories(string(data)) {
					h.roots[strings.Trim(root, "/")] = true
				}
			}
		}
	}
	return h, nil
}

// find returns the paths of those that an #include directive can refer to. The directory
// is that of the header which has it, or empty.
func (h *headers) find(include, directory string) []string {
	var result []string
	add := func(root string) {
		if file := path.Clean(root + "/" + include); h.files[file] != "" {
			result = append(result, file)
		}
	}
	for root := range h.roots {
		add(root)
	}
	if directory != "" {
		add(directory)
	}
	return result
}

// mentioned returns the paths of those that the scripts of a project may check for.
func (h *headers) mentioned(sources string) ([]string, error) {
	var result []string
	return result, files.Visit(sources, func(name string, entry fs.DirEntry) error {
		if !checks.MatchString(entry.Name()) || !artifact.IsFile(sources+"/"+name) {
			return nil
		}
		data, err := os.ReadFile(sources + "/" + name)
		for _, include := range mentioned.FindAll(data, -1) {
			result = append(result, h.find(string(include), "")...)
		}
		return err
	})
}

// included returns those of a list, and what they include.
func (h *headers) included(queue []string) (map[string]bool, error) {
	result := map[string]bool{}
	for len(queue) > 0 {
		file := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if result[file] {
			continue
		}
		result[file] = true
		data, err := os.ReadFile(h.files[file])
		if err != nil {
			return nil, err
		}
		for _, include := range patterns.Includes(data) {
			queue = append(queue, h.find(include, path.Dir(file))...)
		}
	}
	return result, nil
}

// readNames returns what earlier attempts turned out to need.
func readNames(previous, needed string) (map[string]bool, error) {
	result := map[string]bool{}
	if previous != "" {
		var index map[string]string
		if err := pyjson.ReadFile(previous+"/index.json", &index); err != nil {
			return nil, err
		}
		for name := range index {
			result[pyjson.Decode(name)] = true
		}
	}
	if needed != "" {
		var names []string
		if err := pyjson.ReadFile(needed, &names); err != nil {
			return nil, err
		}
		for _, name := range names {
			result[pyjson.Decode(name)] = true
		}
	}
	return result, nil
}

func selectHeaders(output, sources, previous, needed string, interfaces []string) error {
	h, err := newHeaders(interfaces)
	if err != nil {
		return err
	}
	names, err := readNames(previous, needed)
	if err != nil {
		return err
	}
	queue, err := h.mentioned(sources)
	if err != nil {
		return err
	}
	for name := range names {
		// An edit can have removed some.
		if header, ok := h.names[name]; ok {
			queue = append(queue, header.path)
		}
	}
	paths, err := h.included(queue)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	index := map[string]string{}
	for name, header := range h.names {
		// Others can provide the same path, in which case either could be the one that is used.
		if !paths[header.path] && !names[name] {
			continue
		}
		if empty, err := isEmpty(header.full); err != nil {
			return err
		} else if empty {
			continue
		}
		digest := sha256.Sum256([]byte(name))
		index[name] = hex.EncodeToString(digest[:16])
		if err := files.CopyContents(header.full, output+"/"+index[name]); err != nil {
			return err
		}
	}
	return pyjson.WriteFile(output+"/index.json", index)
}

func main() {
	program.Main(func(*os.File) error {
		arguments := os.Args[1:]
		switch {
		case len(arguments) == 4 && arguments[0] == "omit":
			return omit(arguments[1], arguments[2], arguments[3])
		case len(arguments) >= 5 && arguments[0] == "select":
			return selectHeaders(arguments[1], arguments[2], arguments[3], arguments[4], arguments[5:])
		}
		return fmt.Errorf("usage: %s omit|select ..., not %q", os.Args[0], arguments)
	})
}
