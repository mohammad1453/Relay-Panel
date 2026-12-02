// Package ops installs, updates, backs up and removes Relay on a Linux server.
//
// Everything Relay puts on a server is listed in Paths. Uninstall removes all
// of it, and also the files of the old Python version when they are there.
package ops

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

var in = bufio.NewReader(os.Stdin)

func say(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func step(format string, args ...any) { fmt.Printf("\033[36m==>\033[0m "+format+"\n", args...) }

func warn(format string, args ...any) { fmt.Printf("\033[33m!\033[0m "+format+"\n", args...) }

func ok(format string, args ...any) { fmt.Printf("\033[32m✓\033[0m "+format+"\n", args...) }

// ask shows a question with a default answer in brackets.
func ask(question, def string) string {
	if def != "" {
		fmt.Printf("%s [%s]: ", question, def)
	} else {
		fmt.Printf("%s: ", question)
	}
	line, _ := in.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		return def
	}
	return line
}

// askSecret reads a password without showing it.
func askSecret(question string) string {
	fmt.Printf("%s: ", question)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		raw, _ := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		return strings.TrimSpace(string(raw))
	}
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line)
}

// yes asks a yes/no question.
func yes(question string, def bool) bool {
	hint := "y/N"
	if def {
		hint = "Y/n"
	}
	answer := strings.ToLower(ask(question+" ("+hint+")", ""))
	if answer == "" {
		return def
	}
	return answer == "y" || answer == "yes"
}
