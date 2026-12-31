package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ImagePin is one kustomization `images:` override.
type ImagePin struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
}

var (
	digestRe = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	// yamlScalarRe matches tags YAML would read as something other than a
	// string: numbers (a short commit like 0477393, 1234e56, 1_000) and
	// base-prefixed integers. kustomize then rejects the file ("cannot
	// unmarshal number into ... newTag of type string").
	yamlScalarRe = regexp.MustCompile(`^[-+]?(\.?[0-9][0-9_]*)(\.[0-9_]*)?([eE][-+]?[0-9]+)?$|^0[xXoObB]|^\.?(inf|Inf|INF|nan|NaN|NAN)$`)
)

// ErrNoImagePin: the file has no pin for that image.
var ErrNoImagePin = errors.New("no image pin")

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return strings.Trim(v, `"'`)
}

// keyValue splits "key: value" (after any "- "), or returns ok=false.
func keyValue(line string) (key, value string, ok bool) {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "- ")
	k, v, found := strings.Cut(t, ":")
	if !found || strings.ContainsAny(k, " \t") {
		return "", "", false
	}
	return k, unquote(v), true
}

// imageEntry locates the `images:` block and the entry for name.
type imageEntry struct {
	blockEnd   int // index after the images block's last line (-1: no block)
	start, end int // entry's line range [start, end) (start -1: no entry)
	fieldInd   int // indent of the entry's fields
}

func findImageEntry(lines []string, name string) imageEntry {
	e := imageEntry{blockEnd: -1, start: -1}
	for i, l := range lines {
		if strings.TrimRight(l, " ") != "images:" {
			continue
		}
		j := i + 1
		for j < len(lines) && (strings.TrimSpace(lines[j]) == "" || indentOf(lines[j]) > 0 || strings.HasPrefix(lines[j], "- ")) {
			j++
		}
		// Trailing blank lines belong after the block.
		for j > i+1 && strings.TrimSpace(lines[j-1]) == "" {
			j--
		}
		e.blockEnd = j
		for k := i + 1; k < j; k++ {
			if !strings.HasPrefix(strings.TrimSpace(lines[k]), "- ") {
				continue
			}
			dash := indentOf(lines[k])
			end := k + 1
			for end < j && !(indentOf(lines[end]) == dash && strings.HasPrefix(strings.TrimSpace(lines[end]), "- ")) {
				end++
			}
			for m := k; m < end; m++ {
				if key, v, ok := keyValue(lines[m]); ok && key == "name" && v == name {
					e.start, e.end, e.fieldInd = k, end, dash+2
					return e
				}
			}
			k = end - 1
		}
		return e
	}
	return e
}

// CurrentImagePin returns the pin for name in a kustomization file.
func CurrentImagePin(content, name string) (ImagePin, error) {
	lines := strings.Split(content, "\n")
	e := findImageEntry(lines, name)
	if e.start < 0 {
		return ImagePin{}, ErrNoImagePin
	}
	var pin ImagePin
	for _, l := range lines[e.start:e.end] {
		if k, v, ok := keyValue(l); ok {
			switch k {
			case "newTag":
				pin.Tag = v
			case "digest":
				pin.Digest = v
			}
		}
	}
	return pin, nil
}

// yamlTag renders a tag for a YAML value, quoted when it would otherwise
// not read back as a string.
func yamlTag(tag string) string {
	switch strings.ToLower(tag) {
	case "true", "false", "yes", "no", "on", "off", "y", "n", "null", "~":
		return `"` + tag + `"`
	}
	if yamlScalarRe.MatchString(tag) {
		return `"` + tag + `"`
	}
	return tag
}

// SetImagePin sets name's newTag and digest in a kustomization file,
// changing only those lines (comments, order and every other line are
// kept), adding the entry or the `images:` block if missing. An empty
// digest removes the digest line: a stale digest would win over the new
// tag. Returns the new content and the previous pin.
func SetImagePin(content, name string, pin ImagePin) (string, ImagePin, error) {
	if name == "" || strings.ContainsAny(name, " \n:") && !strings.Contains(name, "/") {
		return "", ImagePin{}, fmt.Errorf("invalid image name %q", name)
	}
	if !tagRe.MatchString(pin.Tag) {
		return "", ImagePin{}, fmt.Errorf("invalid image tag %q", pin.Tag)
	}
	if pin.Digest != "" && !digestRe.MatchString(pin.Digest) {
		return "", ImagePin{}, fmt.Errorf("invalid image digest %q", pin.Digest)
	}
	prev, _ := CurrentImagePin(content, name)
	lines := strings.Split(content, "\n")
	e := findImageEntry(lines, name)

	fields := func(ind int) []string {
		pad := strings.Repeat(" ", ind)
		out := []string{pad + "newTag: " + yamlTag(pin.Tag)}
		if pin.Digest != "" {
			out = append(out, pad+"digest: "+pin.Digest)
		}
		return out
	}

	switch {
	case e.start >= 0:
		// Replace each field where it is; insert only what's missing:
		// newTag after the name (or newName), digest after newTag.
		pad := strings.Repeat(" ", e.fieldInd)
		var entry []string
		tagAt, anchor := -1, 0
		for _, l := range lines[e.start:e.end] {
			k, _, ok := keyValue(l)
			isField := ok && !strings.HasPrefix(strings.TrimSpace(l), "- ")
			switch {
			case isField && k == "newTag":
				entry = append(entry, pad+"newTag: "+yamlTag(pin.Tag))
				tagAt = len(entry) - 1
				continue
			case isField && k == "digest":
				continue // re-added after newTag below
			}
			entry = append(entry, l)
			if ok && (k == "name" || k == "newName") {
				anchor = len(entry)
			}
		}
		if tagAt < 0 {
			entry = append(entry[:anchor], append([]string{pad + "newTag: " + yamlTag(pin.Tag)}, entry[anchor:]...)...)
			tagAt = anchor
		}
		if pin.Digest != "" {
			entry = append(entry[:tagAt+1], append([]string{pad + "digest: " + pin.Digest}, entry[tagAt+1:]...)...)
		}
		lines = append(lines[:e.start], append(entry, lines[e.end:]...)...)

	case e.blockEnd >= 0:
		add := append([]string{"  - name: " + name}, fields(4)...)
		lines = append(lines[:e.blockEnd], append(add, lines[e.blockEnd:]...)...)

	default:
		for len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, "images:", "  - name: "+name)
		lines = append(lines, fields(4)...)
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n"), prev, nil
}
