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

// Seams for tests; production never changes them.
var (
	rootStrayScan = rootguard.Candidates
	rootStrayNow  = time.Now
)

// rootStraysReport is the --json shape: candidates plus every warning that
// would otherwise go to stderr.
type rootStraysReport struct {
	Candidates []rootguard.Candidate `json:"candidates"`
	Warnings   []string              `json:"warnings"`
}

// cmdRootStrays lists the direct children of the fixed drive roots that
// look like strays. It reads only unless --sweep --yes is given. Without
// --yes a sweep is a dry run: it says which entries would be removed and
// changes nothing.
func cmdRootStrays(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("root-strays", stderr)
	olderThan := fs.Duration("older-than", rootguard.DefaultMaxAge, "with --sweep, remove only entries whose newest file and directory timestamps are at least this old")
	sweep := fs.Bool("sweep", false, "with --yes, remove the listed entries older than --older-than; without --yes, list what it would remove and change nothing")
	yes := fs.Bool("yes", false, "with --sweep, perform the removal")
	asJSON := fs.Bool("json", false, "emit the list as JSON")
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: "bad flags for root-strays"}
	}
	if fs.NArg() != 0 {
		return usagef("root-strays takes no arguments, got %q", fs.Arg(0))
	}
	if *olderThan < 0 {
		return usagef("--older-than must be >= 0, got %s", *olderThan)
	}
	if *sweep && *olderThan == 0 {
		return usagef("--older-than must be > 0 with --sweep")
	}
	if *yes && !*sweep {
		return usagef("--yes requires --sweep")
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
	now := rootStrayNow()
	var sweepErr error
	if *sweep {
		if *yes {
			res, serr := rootguard.Sweep(cands, *olderThan, now)
			sweepErr = serr
			hit := make(map[string]rootguard.Candidate, len(res.Removed))
			for _, c := range res.Removed {
				hit[c.Path] = c
			}
			for i := range cands {
				if c, ok := hit[cands[i].Path]; ok {
					cands[i].Removed = true
					cands[i].Unreadable = c.Unreadable
					cands[i].Skipped = c.Skipped
					cands[i].Error = c.Error
					cands[i].Truncated = c.Truncated
					cands[i].Size, cands[i].Files, cands[i].Newest = c.Size, c.Files, c.Newest
				}
			}
			for _, s := range res.Skipped {
				for i := range cands {
					if cands[i].Path == s.Path {
						cands[i].Unreadable = s.Unreadable
						cands[i].Error = s.Error
						break
					}
				}
			}
		} else {
			for i := range cands {
				fresh, would := rootguard.RemovableDetail(cands[i], *olderThan, now)
				cands[i] = fresh
				cands[i].WouldRemove = would
			}
		}
	}
	for _, c := range cands {
		if c.Unreadable {
			addWarning(fmt.Sprintf("cannot measure %s: %s", textsafe.Escape(c.Path), textsafe.Escape(c.Error)))
		} else if c.Error != "" {
			verb := "kept"
			if c.Removed {
				verb = "removed with error"
			}
			addWarning(fmt.Sprintf("%s %s: %s", verb, textsafe.Escape(c.Path), textsafe.Escape(c.Error)))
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
			if *sweep {
				switch {
				case c.Removed && c.Error != "":
					action = "  removed (error: " + textsafe.Escape(c.Error) + ")"
				case c.Removed:
					action = "  removed"
				case c.WouldRemove:
					action = "  would remove"
				case c.Error != "":
					action = "  kept: " + textsafe.Escape(c.Error)
				case c.Truncated:
					action = "  kept (too large to verify)"
				default:
					action = "  kept"
				}
			} else if c.Unreadable {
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
	if sweepErr != nil {
		return exitWith(ExitState, "root-strays: %v", sweepErr)
	}
	return nil
}
