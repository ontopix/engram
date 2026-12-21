package keyfile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// The same rule as ENGRAM_HTTPS_TOKEN_ENV: an upper-case variable name that
// cannot collide with engram's or Git's own variables.
var variableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// ValidVariableName reports whether name may hold a private key password.
func ValidVariableName(name string) bool {
	return variableName.MatchString(name) && !strings.HasPrefix(name, "ENGRAM_") &&
		!strings.HasPrefix(name, "GIT_") && name != "LC_ALL"
}

// ErrNoPassword means the key file is sealed and no password source exists.
var ErrNoPassword = errors.New("private key file is sealed: give --private-key-password-env NAME or --private-key-password-file FILE, or run in a terminal")

// Source says where a password comes from. The first source present wins:
// Env, then File, then a prompt on the controlling terminal unless NoInput.
type Source struct {
	Env     string    // name of an environment variable holding the password
	File    string    // path of a file holding the password; "-" is Stdin
	Stdin   io.Reader // used when File is "-"
	NoInput bool
	Getenv  func(string) string
}

func (s Source) getenv(name string) string {
	if s.Getenv != nil {
		return s.Getenv(name)
	}
	return os.Getenv(name)
}

// Present reports whether any non-interactive source is configured.
func (s Source) Present() bool { return s.Env != "" || s.File != "" }

func trimLine(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	return bytes.TrimSuffix(b, []byte("\r"))
}

// Password resolves the password. prompt is shown on the terminal when the
// terminal is used. confirm asks twice and requires equal answers.
func (s Source) Password(prompt string, confirm bool) ([]byte, error) {
	switch {
	case s.Env != "":
		if !ValidVariableName(s.Env) {
			return nil, fmt.Errorf("invalid password variable name")
		}
		v, ok := os.LookupEnv(s.Env)
		if s.Getenv != nil {
			v = s.Getenv(s.Env)
			ok = v != ""
		}
		if !ok || v == "" {
			return nil, fmt.Errorf("password variable %s is not set", s.Env)
		}
		return []byte(v), nil
	case s.File == "-":
		if s.Stdin == nil {
			return nil, ErrNoPassword
		}
		line, err := bufio.NewReader(io.LimitReader(s.Stdin, 4096)).ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		if p := trimLine(line); len(p) > 0 {
			return p, nil
		}
		return nil, ErrNoPassword
	case s.File != "":
		data, err := readPasswordFile(s.File)
		if err != nil {
			return nil, err
		}
		return data, nil
	case s.NoInput:
		return nil, ErrNoPassword
	}
	first, err := ask(prompt)
	if err != nil {
		return nil, err
	}
	if confirm {
		second, err := ask("Repeat the password: ")
		if err != nil {
			clear(first)
			return nil, err
		}
		defer clear(second)
		if !bytes.Equal(first, second) {
			clear(first)
			return nil, errors.New("the passwords do not match")
		}
	}
	return first, nil
}

func readPasswordFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("password file must be a regular file with mode 0600 or 0400")
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, err
	}
	data = trimLine(data)
	if len(data) == 0 {
		return nil, errors.New("password file is empty")
	}
	return data, nil
}

func ask(prompt string) ([]byte, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, ErrNoPassword
	}
	defer tty.Close()
	restore, err := noEcho(tty)
	if err != nil {
		return nil, ErrNoPassword
	}
	fmt.Fprint(tty, prompt)
	line, readErr := bufio.NewReader(io.LimitReader(tty, 4096)).ReadBytes('\n')
	restore()
	fmt.Fprintln(tty)
	if readErr != nil && readErr != io.EOF {
		return nil, readErr
	}
	p := trimLine(line)
	if len(p) == 0 {
		return nil, ErrNoPassword
	}
	return p, nil
}
