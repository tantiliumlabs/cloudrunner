package domain

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	buildArgNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	tagSuffixRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
)

// ValidateBuildSettings checks Docker build arguments and the image tag
// suffix. Arguments reach the build one per line, so a value can't contain
// a line break.
func ValidateBuildSettings(args map[string]string, tagSuffix string) error {
	for name, value := range args {
		if !buildArgNameRe.MatchString(name) {
			return fmt.Errorf("build argument %q: names are letters, digits and underscores", name)
		}
		if strings.ContainsAny(value, "\r\n\x00") || len(value) > 2048 {
			return fmt.Errorf("build argument %s: the value must be one line of at most 2048 characters", name)
		}
	}
	if tagSuffix != "" && !tagSuffixRe.MatchString(tagSuffix) {
		return fmt.Errorf("tag suffix %q must be lowercase letters, digits and dashes", tagSuffix)
	}
	return nil
}
