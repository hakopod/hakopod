package spec

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var publicPathPattern = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)

// normalizePublicPaths checks and sorts the exact paths a public service
// routes. An empty list keeps the default of routing every path.
func normalizePublicPaths(s *Service) error {
	if len(s.PublicPaths) == 0 {
		return nil
	}
	if !s.Public {
		return errors.New("public_paths: requires a public service")
	}
	if len(s.PublicPaths) > 16 {
		return errors.New("public_paths: at most 16 paths")
	}
	s.PublicPaths = slices.Clone(s.PublicPaths)
	slices.Sort(s.PublicPaths)
	for i, path := range s.PublicPaths {
		// Kubernetes refuses an ingress path with an empty or "." segment.
		if len(path) > 256 || !publicPathPattern.MatchString(path) || strings.Contains(path, "//") || strings.Contains(path, "..") || strings.Contains(path+"/", "/./") {
			return errors.New("public_paths: use exact paths such as /v1/models, at most 256 characters, with letters, digits, dots, underscores, tildes, slashes or hyphens and no wildcards, empty segments or dot segments")
		}
		if i > 0 && s.PublicPaths[i-1] == path {
			return fmt.Errorf("public_paths: %s is listed twice", path)
		}
	}
	return nil
}
