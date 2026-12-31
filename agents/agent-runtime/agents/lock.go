package agentdefs

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// LockFile is the committed record of which content each agent version names.
const LockFile = "versions.lock.json"

// Locked is one agent's entry in LockFile.
type Locked struct {
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

// Lock maps an agent ID to the version and digest it was last released with.
type Lock map[string]Locked

// ParseLock reads LockFile.
func ParseLock(data []byte) (Lock, error) {
	l := Lock{}
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", LockFile, err)
	}
	return l, nil
}

// Next returns the lock for defs. It refuses an agent whose content changed
// without a higher version: a version names one exact definition, and the
// Agent Registry refuses a changed one under a version it already holds.
func (l Lock) Next(defs []*Definition) (Lock, error) {
	next := Lock{}
	var bad []string
	for _, d := range defs {
		old, ok := l[d.ID]
		switch {
		case !ok || (old.Version == d.Version && old.Digest == d.Digest):
		case !higher(d.Version, old.Version):
			bad = append(bad, fmt.Sprintf("%s changed but its version went %s -> %s; raise it in agents/%s/agent.yaml", d.ID, old.Version, d.Version, d.ID))
		}
		next[d.ID] = Locked{Version: d.Version, Digest: d.Digest}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return nil, fmt.Errorf("%s", strings.Join(bad, "\n"))
	}
	return next, nil
}

// Encode renders the lock as it is committed.
func (l Lock) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// higher reports whether MAJOR.MINOR.PATCH version a is above b.
func higher(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(x) && i < len(y); i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}
