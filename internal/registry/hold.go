package registry

import "os"

// HasTag says whether repo has tag.
func (s *Server) HasTag(repo, tag string) bool {
	if !nameRe.MatchString(repo) || !tagRe.MatchString(tag) {
		return false
	}
	_, err := os.Stat(s.tagPath(repo, tag))
	return err == nil
}

// Fits says whether size more bytes would leave the registry's disk above
// its free-space reserve (minFree), so a push of that size can go ahead.
func (s *Server) Fits(size uint64) bool {
	free, ok := s.freeBytes()
	if !ok {
		return false
	}
	return free >= size && free-size >= s.minFree()
}
