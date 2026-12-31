package bazelidiom

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// Report audits BUILD files that a converter wrote. It prints the findings, and also
// writes these to a JSON file if name isn't empty, as an array that may be empty.
func Report(bodies [][]byte, output io.Writer, name string) error {
	findings := []Finding{}
	for _, body := range bodies {
		found, err := Audit(body)
		if err != nil {
			return err
		}
		findings = append(findings, found...)
	}
	if _, err := io.WriteString(output, FormatFindings(findings)); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	body, err := json.MarshalIndent(findings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, body, 0o644)
}
