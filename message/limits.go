package message

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template/parse"
)

// Customers write templates, so one must not be able to keep the server busy
// or fill its memory. These are far above what an email needs.
const (
	maxSteps  = 20000   // turns of all loops together, and uses of other templates
	maxOutput = 4 << 20 // bytes
	maxValue  = 1 << 20 // bytes made by one print
	maxPad    = 1000    // width in printf
)

var (
	errTooLong  = errors.New("the email is too large")
	errTooBusy  = errors.New("the template repeats too often")
	padding     = regexp.MustCompile(`%[^a-zA-Z%]*`)
	number      = regexp.MustCompile(`\d+`)
	stepExample = func() *parse.Tree {
		trees, err := parse.Parse("step", "{{"+stepName+"}}", "", "", map[string]any{stepName: true})
		if err != nil {
			panic(err)
		}
		return trees["step"]
	}()
)

const stepName = "leapmailr_step"

// limited is a writer that stops a template which produces too much.
type limited struct {
	buf  []byte
	left int
}

func newLimited() *limited { return &limited{left: maxOutput} }

func (l *limited) Write(p []byte) (int, error) {
	if l.left -= len(p); l.left < 0 {
		return 0, errTooLong
	}
	l.buf = append(l.buf, p...)
	return len(p), nil
}

func (l *limited) String() string { return string(l.buf) }

// safeFuncs counts steps, and replaces the built-in functions that can make
// very large values out of small ones.
func safeFuncs() map[string]any {
	steps := 0
	small := func(copies int, args []any) error {
		size := 0
		for _, a := range args {
			size += len(fmt.Sprint(a))
		}
		if size*max(copies, 1) > maxValue {
			return errTooLong
		}
		return nil
	}
	return map[string]any{
		stepName: func() (string, error) {
			if steps++; steps > maxSteps {
				return "", errTooBusy
			}
			return "", nil
		},
		"print": func(args ...any) (string, error) {
			if err := small(1, args); err != nil {
				return "", err
			}
			return fmt.Sprint(args...), nil
		},
		"println": func(args ...any) (string, error) {
			if err := small(1, args); err != nil {
				return "", err
			}
			return fmt.Sprintln(args...), nil
		},
		"printf": func(format string, args ...any) (string, error) {
			verbs := padding.FindAllString(format, -1)
			for _, v := range verbs {
				for _, n := range number.FindAllString(v, -1) {
					if width, err := strconv.Atoi(n); err != nil || width > maxPad {
						return "", errTooLong
					}
				}
				if strings.Contains(v, "*") {
					return "", errors.New("printf can't take a width from a value")
				}
			}
			if err := small(len(verbs), args); err != nil {
				return "", err
			}
			return fmt.Sprintf(format, args...), nil
		},
	}
}

// countSteps adds a step to the start of every loop and every named template.
func countSteps(tree *parse.Tree) {
	if tree == nil || tree.Root == nil {
		return
	}
	addSteps(tree.Root)
	addStep(tree.Root)
}

func addStep(list *parse.ListNode) {
	list.Nodes = append([]parse.Node{stepExample.Root.Nodes[0].Copy()}, list.Nodes...)
}

func addSteps(list *parse.ListNode) {
	if list == nil {
		return
	}
	for _, n := range list.Nodes {
		switch n := n.(type) {
		case *parse.RangeNode:
			addSteps(n.List)
			addSteps(n.ElseList)
			addStep(n.List)
		case *parse.IfNode:
			addSteps(n.List)
			addSteps(n.ElseList)
		case *parse.WithNode:
			addSteps(n.List)
			addSteps(n.ElseList)
		}
	}
}
