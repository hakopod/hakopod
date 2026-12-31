package logquery

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// like matches LIKE and ILIKE patterns. The time of a match follows the length
// of the text and never the way the pattern and the text repeat, because the
// pattern is chosen by the reader and the text by the workload.
type like struct {
	fold     bool
	segments []likeSegment // the parts between the % signs
}

// likeSegment is text without %. A segment without _ is a plain substring. With
// _ it is searched with one bit per character, 64 at a time.
type likeSegment struct {
	literal string
	runes   []rune // set only when the segment has a _
	any     []uint64
	at      map[rune][]uint64 // the positions that hold this character, or a _
}

// Character that stands for _; it cannot be part of a normalized pattern.
const anyRune = rune(-1)

func newLike(pattern string, fold bool) like {
	l := like{fold: fold}
	for part := range strings.SplitSeq(pattern, "%") {
		if !strings.Contains(part, "_") {
			l.segments = append(l.segments, likeSegment{literal: l.normalize(part)})
			continue
		}
		var s likeSegment
		for _, r := range l.normalize(part) {
			if r == '_' {
				r = anyRune
			}
			s.runes = append(s.runes, r)
		}
		words := (len(s.runes) + 63) / 64
		s.any, s.at = make([]uint64, words), map[rune][]uint64{}
		for i, r := range s.runes {
			if r == anyRune {
				s.any[i/64] |= 1 << (i % 64)
			}
		}
		for i, r := range s.runes {
			if r == anyRune {
				continue
			}
			if s.at[r] == nil {
				s.at[r] = append([]uint64(nil), s.any...)
			}
			s.at[r][i/64] |= 1 << (i % 64)
		}
		l.segments = append(l.segments, s)
	}
	return l
}

// normalize replaces every invalid byte, so that _ covers it, and for ILIKE
// writes all spellings of a letter the same way.
func (l like) normalize(s string) string {
	if l.fold {
		return strings.Map(foldRune, s)
	}
	if utf8.ValidString(s) {
		return s
	}
	return strings.Map(func(r rune) rune { return r }, s)
}

func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		return r
	}
	smallest := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		smallest = min(smallest, next)
	}
	return smallest
}

func (l like) match(text string) bool {
	text = l.normalize(text)
	first, last := l.segments[0], l.segments[len(l.segments)-1]
	end, ok := first.prefix(text)
	if !ok {
		return false
	}
	text = text[end:]
	if len(l.segments) == 1 {
		return text == ""
	}
	if text, ok = last.cutSuffix(text); !ok {
		return false
	}
	// The leftmost match of each part leaves the most text for the next one.
	for _, s := range l.segments[1 : len(l.segments)-1] {
		if end = s.find(text); end < 0 {
			return false
		}
		text = text[end:]
	}
	return true
}

// prefix returns where the segment ends when text begins with it.
func (s likeSegment) prefix(text string) (end int, ok bool) {
	if s.runes == nil {
		return len(s.literal), strings.HasPrefix(text, s.literal)
	}
	for _, want := range s.runes {
		if end == len(text) {
			return 0, false
		}
		r, size := utf8.DecodeRuneInString(text[end:])
		if want != anyRune && want != r {
			return 0, false
		}
		end += size
	}
	return end, true
}

func (s likeSegment) cutSuffix(text string) (string, bool) {
	if s.runes == nil {
		return strings.CutSuffix(text, s.literal)
	}
	start := len(text)
	for range s.runes {
		if start == 0 {
			return "", false
		}
		_, size := utf8.DecodeLastRuneInString(text[:start])
		start -= size
	}
	_, ok := s.prefix(text[start:])
	return text[:start], ok
}

// find returns the end of the first match, or -1.
func (s likeSegment) find(text string) int {
	if s.runes == nil {
		at := strings.Index(text, s.literal)
		if at < 0 {
			return -1
		}
		return at + len(s.literal)
	}
	last := len(s.runes) - 1
	// Bit i of state says that the text read so far ends with characters 0 to i.
	state := make([]uint64, len(s.any))
	for at, r := range text {
		here, ok := s.at[r]
		if !ok {
			here = s.any
		}
		carry := uint64(1)
		for i, word := range state {
			state[i] = (word<<1 | carry) & here[i]
			carry = word >> 63
		}
		if state[last/64]&(1<<(last%64)) != 0 {
			return at + utf8.RuneLen(r)
		}
	}
	return -1
}
