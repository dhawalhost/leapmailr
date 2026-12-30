package service

import (
	"fmt"

	apperrors "github.com/dhawalhost/gokit/errors"
)

const (
	codeInvalid  = "INVALID_REQUEST"
	codeNotFound = "NOT_FOUND"
)

// ErrNotFound is returned when something doesn't exist or belongs to someone else.
var ErrNotFound error = apperrors.NotFound(codeNotFound, "not found")

// invalid is an error the caller can fix. Its message is shown to them.
func invalid(format string, args ...interface{}) error {
	return apperrors.BadRequest(codeInvalid, fmt.Sprintf(format, args...))
}

// missing is ErrNotFound with a name for what was looked for.
func missing(what string) error { return apperrors.NotFound(codeNotFound, what+" not found") }

func hasCode(err error, code string) bool {
	e, ok := apperrors.IsAppError(err)
	return ok && e.Code == code
}

// IsInvalid reports whether the caller can fix this error.
func IsInvalid(err error) bool { return hasCode(err, codeInvalid) }

// IsNotFound reports whether something doesn't exist for this user.
func IsNotFound(err error) bool { return hasCode(err, codeNotFound) }
