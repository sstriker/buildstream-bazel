package unitbuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// correctRecords replaces the lists of files that Python packages have. These have a digest
// of each, which for compiled ones was that of a placeholder. It returns the paths of the new
// ones by their name.
func (l *linker) correctRecords(directory string) (map[string]string, error) {
	a, err := artifact.Load(directory)
	if err != nil {
		return nil, err
	}
	names, err := a.Files()
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, name := range names {
		if !strings.HasSuffix(name, ".dist-info/RECORD") {
			continue
		}
		data, err := os.ReadFile(a.Path + "/files/" + name)
		if err != nil {
			return nil, err
		}
		corrected, err := l.correctRecord(path.Dir(path.Dir(name)), data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if bytes.Equal(corrected, data) {
			continue
		}
		output := l.output(l.new(""))
		if err := os.WriteFile(output, corrected, 0o644); err != nil {
			return nil, err
		}
		result[name] = output
	}
	return result, nil
}

func (l *linker) correctRecord(directory string, data []byte) ([]byte, error) {
	var result bytes.Buffer
	for line := range bytes.Lines(data) {
		fields, err := csv.NewReader(bytes.NewReader(line)).Read()
		if err != nil || len(fields) != 3 || !strings.HasPrefix(fields[1], "sha256=") {
			// An empty line, or one for something else.
			result.Write(line)
			continue
		}
		file := l.index.Installed[path.Join(directory, fields[0])]
		if !isOutput(file.Input) {
			result.Write(line)
			continue
		}
		// Commands that change the installed file, such as strip, do so later.
		contents, err := os.ReadFile(l.created[file.Input.Recipes[0]])
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(contents)
		fields[1], fields[2] = "sha256="+base64.RawURLEncoding.EncodeToString(digest[:]), fmt.Sprint(len(contents))
		writer := csv.NewWriter(&result)
		writer.UseCRLF = bytes.HasSuffix(line, []byte("\r\n"))
		_ = writer.Write(fields)
		writer.Flush()
		if err := writer.Error(); err != nil {
			return nil, err
		}
	}
	return result.Bytes(), nil
}

// isOutput is whether an input is what a single recipe yields.
func isOutput(i *units.Input) bool {
	return i != nil && !i.Archive && len(i.Recipes) == 1
}
