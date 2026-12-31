package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What folders and categories are called, and which folder is in which category. Until
// somebody could change that, a folder kept the name it had on disk the day it was added, and
// the way into another category was to take it off the list and add it again.
//
// Neither is what anything goes by. Backups are filed under a folder's ID, which stays the
// same, and what a category is called is for whoever reads it.

// longestName is how many characters a name can have. More than that is no name, and there
// is nowhere to show it.
const longestName = 80

// tidyName is a name as it was typed, without what nobody means by one: spaces around it, or
// a line break that came along with something copied.
func tidyName(s string) (string, error) {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	switch {
	case s == "":
		return "", errors.New("Type a name.")
	case utf8.RuneCountInString(s) > longestName:
		return "", fmt.Errorf("That is too long. A name can have %d characters.", longestName)
	}
	return s, nil
}

// RenameSource gives a folder another name. Two folders may have the same one, as
// D:\Projects and E:\Projects do.
func (c *Config) RenameSource(id, name string) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	name, err := tidyName(name)
	if err != nil {
		return err
	}
	c.Sources[i].Name = name
	return nil
}

// MoveSource puts a folder into another category. Whatever it has not been given itself comes
// from that one from then on: when it is backed up, how much is kept, and where it goes.
//
// An archived one is still to be looked for where it was archived to, so that is written down
// on the folder itself, as SendCategory does it.
func (c *Config) MoveSource(id, category string) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	if _, ok := c.Category(category); !ok {
		return ErrNoCategory
	}
	s := &c.Sources[i]
	if s.Category == category {
		return nil
	}
	if s.Archived {
		s.Repo, s.Also = c.stays(*s)
	}
	s.Category = category
	return nil
}

// nameCategory is a name that a category can have. No two have the same one: there would be
// no telling which of them a folder is to go into.
func (c *Config) nameCategory(id, name string) (string, error) {
	name, err := tidyName(name)
	if err != nil {
		return "", err
	}
	for _, cat := range c.Categories {
		if cat.ID != id && strings.EqualFold(cat.Name, name) {
			return "", fmt.Errorf("There is a category called %s already.", cat.Name)
		}
	}
	return name, nil
}

// colours tell the categories apart, those that a new install starts with first.
var colours = []string{"#e0b054", "#6aa9ff", "#57c98a", "#c58af9", "#f28b82", "#4dc4d6", "#f49ac1", "#a3b18a"}

// AddCategory adds a category and returns it. Its folders go wherever those of the first one
// do: with a second storage in use, one that knew of the first alone would have quietly kept
// a copy less than all the others.
func (c *Config) AddCategory(name string) (Category, error) {
	name, err := c.nameCategory("", name)
	if err != nil {
		return Category{}, err
	}
	cat := Category{
		ID: Unused(NewID("cat", name), func(id string) bool {
			_, taken := c.Category(id)
			// A folder can name one that is gone, and would be in this one all at once.
			return taken || slices.ContainsFunc(c.Sources, func(s Source) bool { return s.Category == id })
		}),
		Name: name, Colour: c.freeColour(), Icon: "file",
		Priority: PriorityNormal, Schedule: "1h", Retention: DefaultFor(PriorityNormal),
	}
	if len(c.Categories) > 0 {
		cat.Repo, cat.Also = c.Categories[0].Repo, slices.Clone(c.Categories[0].Also)
	}
	c.Categories = append(c.Categories, cat)
	return cat, nil
}

// freeColour is the first that the fewest categories have.
func (c *Config) freeColour() string {
	least, best := len(c.Categories)+1, colours[0]
	for _, colour := range colours {
		n := 0
		for _, cat := range c.Categories {
			if strings.EqualFold(cat.Colour, colour) {
				n++
			}
		}
		if n < least {
			least, best = n, colour
		}
	}
	return best
}

// RenameCategory gives a category another name.
func (c *Config) RenameCategory(id, name string) error {
	i := slices.IndexFunc(c.Categories, func(cat Category) bool { return cat.ID == id })
	if i < 0 {
		return ErrNoCategory
	}
	name, err := c.nameCategory(id, name)
	if err != nil {
		return err
	}
	c.Categories[i].Name = name
	return nil
}

// RemoveCategory takes a category off the list, and puts the folders that are in it into
// another one. A folder is always in one: that is where it has everything from that it was
// not given itself.
func (c *Config) RemoveCategory(id, into string) error {
	i := slices.IndexFunc(c.Categories, func(cat Category) bool { return cat.ID == id })
	switch {
	case i < 0:
		return ErrNoCategory
	case len(c.Categories) == 1:
		return errors.New("This is the only category there is, and every folder is in one. Rename it instead.")
	}
	for _, s := range c.Sources {
		if s.Category != id {
			continue
		}
		if into == "" || into == id {
			return fmt.Errorf("%s is still in it. Choose which category it goes into.", s.Name)
		}
		if err := c.MoveSource(s.ID, into); err != nil {
			return err
		}
	}
	c.Categories = slices.Delete(c.Categories, i, i+1)
	return nil
}
