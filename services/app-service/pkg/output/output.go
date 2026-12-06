package output

import (
	"io"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

func WriteYAML(path string, manifest map[string]interface{}) error {
	data, err := Marshal(manifest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func WriteYAMLTo(w io.Writer, manifest map[string]interface{}) error {
	data, err := Marshal(manifest)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func Marshal(manifest map[string]interface{}) ([]byte, error) {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if len(data) > 0 && string(data[:3]) != "---" {
		data = append([]byte("---\n"), data...)
	}
	return data, nil
}
