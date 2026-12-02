package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/deblasis/incoda/internal/rootguard"
	"github.com/deblasis/incoda/internal/textsafe"
)

// Seam for tests; production never changes it.
var rootStrayScan = rootguard.Candidates

// rootStraysReport is the --json shape: candidates plus every warning that
// would otherwise go to stderr.
type rootStraysReport struct {
	Candidates []rootguard.Candidate `json:"candidates"`
	Warnings   []string              `json:"warnings"`
}

// cmdRootStrays lists the direct children of the fixed drive roots whose
// names look like strays. It is read-only: removing an entry is the
// operator's decision.
func cmdRootStrays(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("root-strays", stderr)
	asJSON := fs.Bool("json", false, "emit the list as JSON")
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: "bad flags for root-strays"}
	}
	if fs.NArg() != 0 {
		return usagef("root-strays takes no arguments, got %q", fs.Arg(0))
	}
	cands, err := rootStrayScan()
	warnings := []string{}
	seenWarning := map[string]bool{}
	addWarning := func(s string) {
		if s == "" || seenWarning[s] {
			return
		}
		seenWarning[s] = true
		warnings = append(warnings, s)
	}
	allFailed := false
	if err != nil {
		var se *rootguard.ScanError
		if errors.As(err, &se) {
			if se.Attempted > 0 && se.Failed >= se.Attempted {
				allFailed = true
			}
			for _, e := range se.Errs {
				addWarning(e.Error())
			}
			for _, n := range se.Notes {
				addWarning(n)
			}
		} else {
			addWarning(err.Error())
		}
	}
	if cands == nil {
		cands = []rootguard.Candidate{}
	}
	for _, c := range cands {
		if c.Unreadable {
			addWarning(fmt.Sprintf("cannot measure %s: %s", textsafe.Escape(c.Path), textsafe.Escape(c.Error)))
		}
		if c.Truncated {
			addWarning(fmt.Sprintf("truncated %s: counts incomplete", textsafe.Escape(c.Path)))
		}
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rootStraysReport{Candidates: cands, Warnings: warnings}); err != nil {
			return exitWith(ExitState, "root-strays: %v", err)
		}
	} else {
		for _, w := range warnings {
			fmt.Fprintf(stderr, "incoda: root-strays: %s\n", w)
		}
		for _, c := range cands {
			if c.Unreadable && !c.Dir {
				// Only the path is known; the warning above names why.
				continue
			}
			action := ""
			if c.Unreadable {
				action = "  unreadable (" + textsafe.Escape(c.Error) + ")"
			} else if c.Truncated {
				action = "  truncated"
			}
			fmt.Fprintf(stdout, "%s  size=%d  files=%d  newest=%s%s\n",
				textsafe.Escape(c.Path), c.Size, c.Files, c.Newest.Format(time.RFC3339), action)
		}
	}
	if allFailed {
		return &exitCode{code: ExitState}
	}
	return nil
}
