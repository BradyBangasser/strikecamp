package main

import (
	"bytes"
	"regexp"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/review"
)

var (
	// An example line: "  camp sandbox demo      open demo, or make it".
	helpExample = regexp.MustCompile(`(?m)^( +)(camp(?: [^ \n]+)*)`)
	// A command or flag in cobra's lists: two spaces, its name, a gap.
	helpEntry = regexp.MustCompile(`(?m)^(  )([a-z]+)(  +\S)`)
	helpTitle = regexp.MustCompile(`(?m)^[A-Z][A-Za-z ]*:$`)
)

// styleHelp makes the commands in cobra's help text bold.
func styleHelp(st review.Style, s string) string {
	if !st.On {
		return s
	}
	s = helpExample.ReplaceAllStringFunc(s, func(m string) string {
		p := helpExample.FindStringSubmatch(m)
		return p[1] + st.Command(p[2])
	})
	s = helpEntry.ReplaceAllStringFunc(s, func(m string) string {
		p := helpEntry.FindStringSubmatch(m)
		return p[1] + st.Command(p[2]) + p[3]
	})
	return helpTitle.ReplaceAllStringFunc(s, st.Bold)
}

// boldHelp routes every command's help through styleHelp.
func boldHelp(root *cobra.Command) {
	plain := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		out := c.OutOrStdout()
		var b bytes.Buffer
		c.SetOut(&b)
		plain(c, args)
		c.SetOut(out)
		out.Write([]byte(styleHelp(term.Style(), b.String())))
	})
}
