package main

import (
	"fmt"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
)

// cmdCoverage reports data that looks backed up but is not.
func cmdCoverage() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	links := coverage.Scan(cfg, nil)
	if len(links) == 0 {
		fmt.Println("no symlinks or junctions lead out of any source — nothing can be hiding behind one")
		return nil
	}

	var gaps int
	for _, l := range links {
		switch {
		case l.Gap():
			gaps++
			fmt.Printf("  GAP  %s\n       -> %s\n       %d files, %s, in no snapshot\n",
				l.Path, l.Target, l.Files, humanBytes(l.Bytes))
		case l.Covered:
			fmt.Printf("  ok   %s\n       -> %s (covered by %q)\n", l.Path, l.Target, l.CoveredBy)
		case l.Own:
			fmt.Printf("  ok   %s\n       -> %s (made by Windows, and not followed)\n", l.Path, l.Target)
		case l.Gone:
			fmt.Printf("  ok   %s\n       -> %s (not there)\n", l.Path, l.Target)
		default:
			fmt.Printf("  ok   %s\n       -> %s (empty)\n", l.Path, l.Target)
		}
	}
	if gaps > 0 {
		return fmt.Errorf("%d link(s) point at data nothing backs up", gaps)
	}
	fmt.Println("every link points at data some source already covers")
	return nil
}
