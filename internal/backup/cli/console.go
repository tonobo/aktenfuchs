// Package cli has the commands that read a backup: list, verify and extract.
// They need no server and no database and run on Linux, macOS and Windows, see
// cmd/aktenfuchs-backup.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const secretLimit = 16 << 10

// Console asks people. In tests and scripts it is no terminal.
type Console struct {
	In  io.Reader
	Out io.Writer // results
	Err io.Writer // questions and progress
	// Terminal is set if somebody sits there.
	Terminal bool
	hide     func() (show func())
	lines    *bufio.Reader
}

// Std is the console of the process.
func Std() *Console {
	c := &Console{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
	c.Terminal, c.hide = terminal(os.Stdin)
	return c
}

// Say prints a line about what is going on.
func (c *Console) Say(format string, args ...any) { _, _ = fmt.Fprintf(c.Err, format+"\n", args...) }

// Ask reads a line. What is typed after a question for a secret is not shown.
func (c *Console) Ask(question string, secret bool) (string, error) {
	if c.lines == nil {
		c.lines = bufio.NewReader(io.LimitReader(c.In, 1<<20))
	}
	if c.Terminal {
		_, _ = fmt.Fprint(c.Err, question+": ")
	}
	if secret && c.hide != nil {
		show := c.hide()
		defer func() { show(); _, _ = fmt.Fprintln(c.Err) }()
	}
	line, err := c.lines.ReadString('\n')
	line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff")) // Windows writes such a mark into files
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	if errors.Is(err, io.EOF) {
		return "", fmt.Errorf("no answer to: %s", question)
	}
	return line, err
}

// Secret reads a secret from a file or asks for it. There is no flag for the
// secret itself: other people on the machine could see it.
func (c *Console) Secret(question, file string) (string, error) {
	if file == "" {
		return c.Ask(question, true)
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, secretLimit))
	return strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")), err
}
