package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

const usage = `spareshelf — back up and archive to a restic repository

  setup                        write the default config and store the passwords of its storage
  backup <source-id>           run a backup of one configured source
    --force                    read every file again, and not only those with another size or date
    --read-concurrency <n>     read so many files at once
  snapshots <repo> [tag]       list snapshots
  restore <repo> <id> <dir>    restore a snapshot into dir, or with <id>:<folder> one folder of it;
                               "latest" is the last one that this PC made
    --in-place                 instead of into dir, to where it was, over what is there now
    --fast                     without comparing what came back with the backup
  check <repo> [subset]        verify the repository (e.g. check mine 5%)
  stats <repo>                 repository size
  snapshot-size <repo> <id>...
                               how much each of these snapshots brings back
  forget <repo>                apply retention (refused on append-only repos)
    --prune                    free the space as well
    --tag <tag>                instead, remove all that this PC made with that tag, however new
    --snapshots <id>,<id>...   instead, remove these
    --archives                 with one of those two: also archives, whose files are not on the PC
  maintain <repo>              open the append-only window, prune, close it again
                               (one another machine writes to is pruned directly)
    --dry-run                  only say what would go
  unlock <repo>                clear locks left by interrupted runs
    --all                      and those of runs that are still at it
  window <repo> [status|open|close]
                               inspect or change a repository's append-only flag
  coverage                     find links inside sources whose targets nothing backs up

It ends with 0 when all went well, with 3 when a backup was made that lacks something, and with
1 otherwise.
`

// run does what the arguments say, which are those behind the program's own name.
func run(ctx context.Context, args ...string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return errors.New("no command given")
	}
	name := args[0]
	if slices.Contains([]string{"help", "-h", "-help", "--help"}, name) {
		fmt.Print(usage)
		return nil
	}
	opts := flag.NewFlagSet(name, flag.ContinueOnError)
	opts.SetOutput(io.Discard) // what is wrong is in the error
	do, least, most := command(name, opts)
	if do == nil {
		fmt.Print(usage)
		return fmt.Errorf("unknown command %q", name)
	}

	// Go's parser stops at the first argument that is no option, and here they can be anywhere.
	// It refuses one that the command does not have. They were left unread, so that
	// "maintain --dryrun" cleaned up for real.
	var about []string
	err := opts.Parse(args[1:])
	for err == nil && opts.NArg() > 0 {
		about = append(about, opts.Arg(0))
		err = opts.Parse(opts.Args()[1:])
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Print(usageOf(name))
		return nil
	case err != nil:
		return wrongUse(name, err.Error())
	case len(about) < least:
		return wrongUse(name, "something is missing")
	case len(about) > most:
		return wrongUse(name, fmt.Sprintf("%q is one too many. A path with a space in it goes into quotes", about[most]))
	}
	return do(ctx, about)
}

// command is what the command of that name does, or nil where there is none. It takes between
// least and most arguments, and the options that it puts into opts.
func command(name string, opts *flag.FlagSet) (do func(ctx context.Context, args []string) error, least, most int) {
	at := func(args []string, i int) string { // of one that can be left out
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch name {
	case "setup":
		return func(context.Context, []string) error { return cmdSetup() }, 0, 0
	case "backup":
		force, readers := opts.Bool("force", false, ""), opts.Uint("read-concurrency", 0, "")
		return func(ctx context.Context, args []string) error {
			return cmdBackup(ctx, args[0], *force, int(*readers))
		}, 1, 1
	case "snapshots":
		return func(ctx context.Context, args []string) error { return cmdSnapshots(ctx, args[0], at(args, 1)) }, 1, 2
	case "restore":
		inPlace, fast := opts.Bool("in-place", false, ""), opts.Bool("fast", false, "")
		return func(ctx context.Context, args []string) error {
			switch target := at(args, 2); {
			case *inPlace && target != "":
				return wrongUse(name, "--in-place puts everything back where it was, and not into a folder")
			case !*inPlace && target == "":
				return wrongUse(name, "there is no folder to restore into, nor --in-place")
			default:
				return cmdRestore(ctx, args[0], args[1], target, !*fast)
			}
		}, 2, 3
	case "check":
		return func(ctx context.Context, args []string) error {
			subset := at(args, 1)
			if subset != "" && !readable(subset) { // restic refuses it, which then counted as a check that failed
				return wrongUse(name, fmt.Sprintf("%q is not how much to read back: that is a share like 5%%, a part of several like 3/8, or a size like 2G", subset))
			}
			return cmdCheck(ctx, args[0], subset)
		}, 1, 2
	case "stats":
		return func(ctx context.Context, args []string) error { return cmdStats(ctx, args[0]) }, 1, 1
	case "snapshot-size":
		return func(ctx context.Context, args []string) error { return cmdSnapshotSize(ctx, args[0], args[1:]) }, 2, math.MaxInt
	case "forget":
		var what forgetting
		opts.BoolVar(&what.prune, "prune", false, "")
		opts.BoolVar(&what.archives, "archives", false, "")
		// With nothing in it, as where a script has a variable that is not set, it would be as if
		// the option were not there, and all of the storage cleaned up.
		some := func(into *string) func(string) error {
			return func(value string) error {
				if *into = value; value == "" {
					return errors.New("there is nothing in it")
				}
				return nil
			}
		}
		opts.Func("tag", "", some(&what.tag))
		opts.Func("snapshots", "", some(&what.snapshots))
		return func(ctx context.Context, args []string) error {
			switch {
			case what.tag != "" && what.snapshots != "":
				return wrongUse(name, "it takes either --tag or --snapshots")
			case what.archives && what.tag == "" && what.snapshots == "":
				return wrongUse(name, "--archives goes with --tag or --snapshots")
			default:
				return cmdForget(ctx, args[0], what)
			}
		}, 1, 1
	case "maintain":
		dryRun := opts.Bool("dry-run", false, "")
		return func(ctx context.Context, args []string) error { return cmdMaintain(ctx, args[0], *dryRun) }, 1, 1
	case "unlock":
		all := opts.Bool("all", false, "")
		return func(ctx context.Context, args []string) error { return cmdUnlock(ctx, args[0], *all) }, 1, 1
	case "window":
		return func(ctx context.Context, args []string) error { return cmdWindow(ctx, args[0], at(args, 1)) }, 1, 2
	case "coverage":
		return func(context.Context, []string) error { return cmdCoverage() }, 0, 0
	}
	return nil, 0, 0
}

// wrongUse is the error of a command that was not given what it takes. Nothing was opened yet.
func wrongUse(name, why string) error {
	return fmt.Errorf("%s\n\nusage:\n%s", why, strings.TrimRight(usageOf(name), "\n"))
}

// usageOf is what the usage says of one command.
func usageOf(name string) string {
	var out strings.Builder
	of := false
	for line := range strings.Lines(usage) {
		if rest, in := strings.CutPrefix(line, "  "); !in {
			of = false
		} else if rest[0] != ' ' {
			of = strings.Fields(rest)[0] == name
		}
		if of {
			out.WriteString(line)
		}
	}
	return out.String()
}
