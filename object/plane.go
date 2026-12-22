// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package object

import (
	"errors"
	"fmt"
	"strings"
)

// Plane is the prefix a path is rooted in. A space is one tree, and every
// path of it begins with the one plane:
//
//	files/    objects a person, an application, or an agent stores
//
// The type stays a type so a question and a metric keep naming the plane
// they always named. The predecessor had four planes: a repository's history
// lives on a git host, memory files are a convention under files/ rather
// than a plane of their own (spec 019), and a subtree a program manages is a
// folder like any other (spec 028).
type Plane string

// PlaneFiles is the one plane. Its rules are spec 005's.
const PlaneFiles Plane = "files"

// Prefix is what a path in the plane begins with.
func (p Plane) Prefix() string { return string(p) + "/" }

// Valid reports whether p is the plane.
func (p Plane) Valid() bool { return p == PlaneFiles }

// SplitPath reads the plane a path is rooted in and the rest of the path.
// The rest is what spec 005 gives meaning to; this function refuses an empty
// rest and a path outside the plane and judges nothing else.
func SplitPath(path string) (Plane, string, error) {
	rest, ok := strings.CutPrefix(path, PlaneFiles.Prefix())
	switch {
	case !ok:
		return "", "", fmt.Errorf("object: path %q is in no plane; a path begins with %q", path, PlaneFiles.Prefix())
	case rest == "":
		return "", "", fmt.Errorf("object: path %q names the plane and nothing in it", path)
	}
	return PlaneFiles, rest, nil
}

// CheckPath judges the shape every path of a space has, before a caller reads
// it for its plane: no leading or trailing slash, no segment that is empty,
// "." or "..", and no control character, which neither a database column nor a
// log line can carry. The error is a sentence about the path, so a caller
// puts it in its own refusal as it is.
func CheckPath(path string) error {
	switch {
	case path == "":
		return errors.New("the path is empty")
	case strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/"):
		return fmt.Errorf("the path %q is rooted or ends in a slash", path)
	case strings.ContainsFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return errors.New("the path holds a character this server does not store")
	}
	for segment := range strings.SplitSeq(path, "/") {
		switch segment {
		case "":
			return fmt.Errorf("the path %q has an empty segment", path)
		case ".", "..":
			return fmt.Errorf("the path %q names a segment that is not a name", path)
		}
	}
	return nil
}
