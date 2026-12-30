package source

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"syscall"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, name, want string) {
	t.Helper()
	if data, err := os.ReadFile(name); err != nil || string(data) != want {
		t.Errorf("%s is %q instead of %q (%v)", name, data, want, err)
	}
}

func createTar(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := tar.NewWriter(&output)
	for _, header := range headers {
		content := []byte("content of " + header.Name)
		if header.Typeflag == 0 {
			header.Typeflag, header.Size = tar.TypeReg, int64(len(content))
		}
		if header.Mode == 0 {
			header.Mode = 0o644
		}
		check(t, writer.WriteHeader(&header))
		if header.Typeflag == tar.TypeReg {
			_, err := writer.Write(content)
			check(t, err)
		}
	}
	check(t, writer.Close())
	return output.Bytes()
}

// save writes an archive, and changes to a new directory, as Unpack uses the
// current one.
func save(t *testing.T, data []byte) string {
	t.Helper()
	directory := t.TempDir()
	t.Chdir(directory)
	check(t, os.WriteFile("file", data, 0o644))
	return directory + "/file"
}

func TestUnpack(t *testing.T) {
	plain := createTar(t,
		tar.Header{Name: "./a-1/", Typeflag: tar.TypeDir},
		tar.Header{Name: "./a-1/run", Mode: 0o755},
		tar.Header{Name: "./a-1/sub/file"},
		tar.Header{Name: "./a-1/hard", Typeflag: tar.TypeLink, Linkname: "./a-1/sub/file"},
		tar.Header{Name: "./a-1/soft", Typeflag: tar.TypeSymlink, Linkname: "sub/file"},
		tar.Header{Name: "./a-1/excluded.txt"},
		tar.Header{Name: "./a-1/null", Typeflag: tar.TypeChar},
	)
	var compressedGzip, compressedXZ bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressedGzip)
	xzWriter, err := xz.NewWriter(&compressedXZ)
	check(t, err)
	for _, writer := range []io.WriteCloser{gzipWriter, xzWriter} {
		_, err := writer.Write(plain)
		check(t, err)
		check(t, writer.Close())
	}
	pattern := "a-*"
	for name, data := range map[string][]byte{"tar": plain, "gzip": compressedGzip.Bytes(), "xz": compressedXZ.Bytes()} {
		t.Run(name, func(t *testing.T) {
			archive, output := save(t, data), t.TempDir()
			check(t, Unpack(archive, output, &pattern, []string{"*.txt"}))
			for _, file := range []string{"sub/file", "hard", "soft"} {
				expect(t, output+"/"+file, "content of ./a-1/sub/file")
			}
			if info, err := os.Stat(output + "/run"); err != nil || info.Mode().Perm() != 0o755 {
				t.Errorf("run: %v, %v", info.Mode(), err)
			}
			for _, file := range []string{"excluded.txt", "null", "a-1"} {
				if artifact.Exists(output + "/" + file) {
					t.Errorf("%s exists", file)
				}
			}
		})
	}
}

// A file can have several members. This one is "hello\n".
func TestLzip(t *testing.T) {
	const member = "TFpJUAEMADQZSe6N3T063///3RIAACAwOjYGAAAAAAAAACoAAAAAAAAA"
	data, err := base64.StdEncoding.DecodeString(member)
	check(t, err)
	input, err := decompress(bytes.NewReader(append(data, data...)))
	check(t, err)
	if output, err := io.ReadAll(input); err != nil || string(output) != "hello\nhello\n" {
		t.Errorf("the contents are %q, %v", output, err)
	}
	if _, err := decompress(bytes.NewReader(data[:len(data)-1])); err == nil {
		t.Error("a damaged file was accepted")
	}
}

func TestUnpackStaysInside(t *testing.T) {
	outside := t.TempDir()
	for name, headers := range map[string][]tar.Header{
		"parent":        {{Name: "../file"}},
		"link":          {{Name: "link", Typeflag: tar.TypeSymlink, Linkname: outside}, {Name: "link/file"}},
		"hardlink":      {{Name: "file", Typeflag: tar.TypeLink, Linkname: "../../etc/passwd"}},
		"hardlink-link": {{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, {Name: "file", Typeflag: tar.TypeLink, Linkname: "link/passwd"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Unpack(save(t, createTar(t, headers...)), t.TempDir(), new(string), nil); err == nil {
				t.Error("the archive was accepted")
			}
			if artifact.Exists(outside + "/file") {
				t.Error("a file was written elsewhere")
			}
		})
	}
}

func TestUnpackReplacesLinks(t *testing.T) {
	target := t.TempDir() + "/target"
	check(t, os.WriteFile(target, []byte("original"), 0o644))
	output := t.TempDir()
	check(t, Unpack(save(t, createTar(t,
		tar.Header{Name: "file", Typeflag: tar.TypeSymlink, Linkname: target}, tar.Header{Name: "file"},
	)), output, new(string), nil))
	expect(t, target, "original")
	expect(t, output+"/file", "content of file")
}

func TestUnpackFindsBaseDirectory(t *testing.T) {
	for name, test := range map[string]struct {
		files []tar.Header
		want  string
	}{
		"in a directory":   {[]tar.Header{{Name: "a/file"}}, "file"},
		"next to each":     {[]tar.Header{{Name: "file"}, {Name: "a/other"}, {Name: "b/other"}}, "a/other"},
		"multiple at root": {[]tar.Header{{Name: "one"}, {Name: "two"}}, "one"},
	} {
		t.Run(name, func(t *testing.T) {
			output := t.TempDir()
			check(t, Unpack(save(t, createTar(t, test.files...)), output, nil, nil))
			if !artifact.IsFile(output + "/" + test.want) {
				t.Errorf("there is no %s", test.want)
			}
		})
	}
}

func createZip(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, file := range []struct {
		name string
		mode uint32
	}{{"a/run", syscall.S_IFREG | 0o755}, {"a/sub/", syscall.S_IFDIR | 0o755}, {"a/link", syscall.S_IFLNK | 0o777}, {"b", syscall.S_IFREG | 0o644}} {
		w, err := writer.CreateHeader(&zip.FileHeader{Name: file.name, CreatorVersion: zipCreatorUnix << 8, ExternalAttrs: file.mode << 16})
		check(t, err)
		if file.name[len(file.name)-1] != '/' {
			_, err = io.WriteString(w, "run")
			check(t, err)
		}
	}
	check(t, writer.Close())
	return output.Bytes()
}

func TestUnzip(t *testing.T) {
	archive, output := save(t, createZip(t)), t.TempDir()
	check(t, Unzip(archive, output, "a/", true))
	expect(t, output+"/link", "run")
	if info, err := os.Lstat(output + "/link"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link is not a symlink")
	}
	if info, err := os.Stat(output + "/run"); err != nil || info.Mode()&0o100 == 0 {
		t.Error("the program is not executable")
	}
	if !artifact.IsDirectory(output+"/sub") || artifact.Exists(output+"/b") {
		t.Error("the wrong files are there")
	}
}

func TestFnmatch(t *testing.T) {
	for _, test := range []struct {
		name, pattern string
		want          bool
	}{{"a-1", "a-*", true}, {"a-1/b", "a*b", true}, {"b", "[!a]", true}, {"a", "[!a]", false}, {"a]", "[a]]", true}, {"[a", "[a", true}, {"a.b", "a?b", true}, {"axb", "a.b", false}} {
		if got, err := fnmatch(test.name, test.pattern); err != nil || got != test.want {
			t.Errorf("fnmatch(%q, %q) = %t, %v", test.name, test.pattern, got, err)
		}
	}
}

// Kinds that aren't known are up to programs.
func TestStage(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"project/files", "programs", "sources/0", "sources/1", "tmp"} {
		check(t, os.MkdirAll(directory+"/"+name, 0o755))
	}
	check(t, os.WriteFile(directory+"/project/files/local", []byte("local"), 0o600))
	check(t, os.Symlink(directory+"/project/files", directory+"/sources/0/local"))
	check(t, os.WriteFile(directory+"/sources/1/file", []byte("remote"), 0o644))
	check(t, os.WriteFile(directory+"/programs/stage-my-kind", []byte("#!/bin/sh\ncp $1 $3/description\n"), 0o755))
	var sources []Source
	const other = `{"kind": "my_kind", "option": 1}`
	check(t, json.Unmarshal([]byte(`[
		{"kind": "local", "path": "files"},
		{"kind": "remote", "filename": "run", "executable": true, "directory": "here"},
		`+other+`
	]`), &sources))
	s := &Stager{
		Sources: directory + "/sources", Programs: []string{directory + "/programs"},
		Tools: &sandbox.Proot{Temporary: directory + "/tmp", Output: io.Discard},
	}
	root := directory + "/root"
	check(t, os.Mkdir(root, 0o755))
	check(t, s.Stage(sources, root))
	expect(t, root+"/local", "local")
	expect(t, root+"/here/run", "remote")
	expect(t, root+"/description", other)
	for name, mode := range map[string]os.FileMode{"local": 0o644, "here/run": 0o755} {
		if info, err := os.Stat(root + "/" + name); err != nil || info.Mode().Perm() != mode || !info.ModTime().Equal(modificationTime) {
			t.Errorf("%s: %v, %v", name, info, err)
		}
	}
	s.Programs = nil
	if err := s.Stage(sources, root); err == nil {
		t.Error("a kind without a program was accepted")
	}
}
