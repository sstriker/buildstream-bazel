package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// fetcher gets the archives of projects, and keeps them in a directory by their checksum.
type fetcher struct {
	directory string
	// fetching has the archives that are in use, as projects can have the same one.
	fetching sync.Map
}

// fetch returns the file with an archive.
func (f *fetcher) fetch(url, checksum string) (string, error) {
	get, _ := f.fetching.LoadOrStore(checksum, sync.OnceValues(func() (string, error) {
		name := filepath.Join(f.directory, checksum)
		if _, err := os.Stat(name); err == nil {
			return name, nil
		}
		var err error
		for delay := time.Second; delay < 20*time.Second; delay *= 4 {
			if err = download(url, checksum, name); err == nil {
				return name, nil
			}
			time.Sleep(delay)
		}
		return "", fmt.Errorf("%s: %w", url, err)
	}))
	return get.(func() (string, error))()
}

func download(url, checksum, name string) error {
	response, err := http.Get(url)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	file, err := os.CreateTemp(filepath.Dir(name), "download-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, hash), response.Body)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if actual := hex.EncodeToString(hash.Sum(nil)); actual != checksum {
		return fmt.Errorf("its checksum is %s instead of %s", actual, checksum)
	}
	return os.Rename(file.Name(), name)
}

// extract fetches an archive, and puts what is in one of its directories into another one.
func (f *fetcher) extract(url, checksum, prefix, directory string) error {
	archive, err := f.fetch(url, checksum)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	if strings.HasSuffix(url, ".zip") {
		return fmt.Errorf("%s: only tar archives are supported", url)
	}
	arguments := []string{"--extract", "--no-same-owner", "--file", archive, "--directory", directory}
	if prefix = strings.Trim(prefix, "/"); prefix != "" {
		arguments = append(arguments, "--strip-components="+strconv.Itoa(strings.Count(prefix, "/")+1), "--", prefix)
	}
	if output, err := exec.Command("tar", arguments...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", url, err, output)
	}
	return nil
}

// install provides what find_package() of projects has to find, unless the directory exists
// already.
func (f *fetcher) install(c *corpus, name, program string) error {
	if t := c.toolkits[name]; t != nil {
		return f.installToolkit(t)
	}
	i := c.installations[name]
	if i == nil {
		return fmt.Errorf("there is neither a corpus.install() nor a corpus.cuda() of %s", name)
	}
	if _, err := os.Stat(i.Destination); err == nil {
		return nil
	}
	for dependency := range i.Prefixes {
		if err := f.install(c, dependency, program); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "installing %s to %s\n", name, i.Destination)
	temporary, err := os.MkdirTemp("", "install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	source, prefix := filepath.Join(temporary, "src"), filepath.Join(temporary, "prefix")
	if err := f.extract(i.URL, i.SHA256, i.StripPrefix, source); err != nil {
		return err
	}
	if i.Build {
		command := exec.Command(program, append([]string{source, prefix, i.Destination}, i.Defines...)...)
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("installing %s: %w\n%s", name, err, tail(output))
		}
	} else {
		prefix = source
	}
	// It may be on another file system. Nothing should use a part of it if this fails.
	if output, err := exec.Command("cp", "--archive", prefix, i.Destination+".part").CombinedOutput(); err != nil {
		return fmt.Errorf("installing %s: %w\n%s", name, err, output)
	}
	return os.Rename(i.Destination+".part", i.Destination)
}

// installToolkit does what cuda_toolkit() does.
func (f *fetcher) installToolkit(t *toolkit) error {
	if _, err := os.Stat(t.Destination); err == nil {
		return nil
	}
	fmt.Fprintf(os.Stderr, "installing %s to %s\n", t.Name, t.Destination)
	name, err := f.fetch(t.URL, t.SHA256)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var all map[string]json.RawMessage // Not only components.
	if err := json.Unmarshal(data, &all); err != nil {
		return fmt.Errorf("%s: %w", t.URL, err)
	}
	part := t.Destination + ".part"
	if err := os.MkdirAll(filepath.Join(part, "lib"), 0o755); err != nil {
		return err
	}
	if err := os.Symlink("lib", filepath.Join(part, "lib64")); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	for _, component := range t.Components {
		var platforms struct {
			Linux struct {
				Path   string `json:"relative_path"`
				SHA256 string `json:"sha256"`
			} `json:"linux-x86_64"`
		}
		if err := json.Unmarshal(all[component], &platforms); err != nil {
			return fmt.Errorf("%s: component %s: %w", t.URL, component, err)
		}
		archive := platforms.Linux
		if err := f.extract(t.URL[:strings.LastIndex(t.URL, "/")+1]+archive.Path, archive.SHA256, strings.TrimSuffix(path.Base(archive.Path), ".tar.xz"), part); err != nil {
			return err
		}
	}
	for _, library := range t.EmptyLibraries {
		files, err := filepath.Glob(filepath.Join(part, "lib", "lib"+library+"*"))
		if err != nil {
			return err
		}
		for _, file := range files {
			if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
				continue
			}
			if err := os.Truncate(file, 0); err != nil {
				return err
			}
		}
	}
	return os.Rename(part, t.Destination)
}

// tail returns the end of the output of a command.
func tail(output []byte) []byte {
	return output[max(0, len(output)-3000):]
}
