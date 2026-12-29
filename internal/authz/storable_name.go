package authz

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of OpenFGA for the names in a tuple, with their type.
const (
	maxObjectName = 256 // characters
	maxUserName   = 512 // bytes, with the relation
)

// CheckObjectName returns why OpenFGA cannot store tuples on the object name ("group:ops"), whatever the authorization
// model, or nil if it can. The reason continues a sentence that starts with the name: `must not contain ":"`.
func CheckObjectName(name string) error {
	if err := checkNameID(name); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(name) - maxObjectName; n > 0 {
		return fmt.Errorf("is too long for OpenFGA by %d characters", n)
	}
	return nil
}

// CheckUserName is CheckObjectName for the user of a tuple: name itself ("user:alice"), or with a relation everybody who
// has it to name ("group:ops", "member").
func CheckUserName(name, relation string) error {
	if err := checkNameID(name); err != nil {
		return err
	}
	size := len(name)
	if relation != "" {
		if strings.Contains(name, "*") {
			return errors.New(`must not contain "*"`)
		}
		size += len("#" + relation)
	}
	if size > maxUserName {
		return fmt.Errorf("is too long for OpenFGA by %d bytes", size-maxUserName)
	}
	return nil
}

// checkNameID checks what follows the type in a name.
func checkNameID(name string) error {
	_, id, _ := strings.Cut(name, ":")
	switch id {
	case "":
		return errors.New("must not be empty")
	case "*": // means everybody of the type
		return errors.New(`must not be "*"`)
	}
	for _, r := range id {
		switch {
		case r == ':' || r == '#':
			return fmt.Errorf("must not contain %q", string(r))
		case r == ' ':
			return errors.New("must not contain spaces")
		case unicode.IsControl(r):
			return errors.New("must not contain line breaks, tabs or other control characters")
		}
	}
	return nil
}
