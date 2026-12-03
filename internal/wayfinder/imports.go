package wayfinder

import (
	"slices"
	"strings"
)

// imports collects a file's import lines, as PHP Wayfinder's Imports does.
type imports struct {
	from  []string
	items map[string][]importItem
}

type importItem struct {
	name, alias          string
	typeOnly, isDefault  bool
	wildcard, safeImport bool
}

// imported is the name the file refers to the import by.
func (i importItem) imported() string {
	switch {
	case i.alias != "":
		return i.alias
	case i.safeImport:
		return i.name + upperFirst(xxh128(i.name)[:7])
	default:
		return i.name
	}
}

func (i importItem) String() string {
	if name := i.imported(); i.isDefault || name == i.name {
		return name
	}

	return i.name + " as " + i.imported()
}

func (im *imports) add(from string, item importItem) {
	if im.items == nil {
		im.items = map[string][]importItem{}
	}
	if _, ok := im.items[from]; !ok {
		im.from = append(im.from, from)
	}
	for _, existing := range im.items[from] {
		if existing.name == item.name && existing.typeOnly == item.typeOnly && existing.isDefault == item.isDefault {
			return
		}
	}
	im.items[from] = append(im.items[from], item)
}

// get returns the name a file refers to an import by. Like PHP's Imports, it
// panics for a name that wasn't imported.
func (im *imports) get(name string) string {
	for _, from := range im.from {
		for _, item := range im.items[from] {
			if item.name == name {
				return item.imported()
			}
		}
	}

	panic("wayfinder: " + name + " isn't imported")
}

func (im *imports) lines() []string {
	var lines []string
	for _, from := range im.from {
		var wildcards, defaults, named, types []string
		for _, item := range im.items[from] {
			switch {
			case item.wildcard:
				wildcards = append(wildcards, item.String())
			case item.typeOnly:
				types = append(types, item.String())
			case item.isDefault:
				defaults = append(defaults, item.String())
			default:
				named = append(named, item.String())
			}
		}
		slices.Sort(named)
		slices.Sort(types)
		for _, t := range types {
			named = append(named, "type "+t)
		}
		if len(wildcards) > 0 {
			slices.Sort(wildcards)
			lines = append(lines, "import "+strings.Join(wildcards, ", ")+` from "`+from+`";`)
		}
		var parts []string
		if len(defaults) > 0 {
			parts = append(parts, defaults[0])
		}
		if len(named) > 0 {
			parts = append(parts, "{ "+strings.Join(named, ", ")+" }")
		}
		if len(parts) > 0 {
			lines = append(lines, "import "+strings.Join(parts, ", ")+` from "`+from+`";`)
		}
	}

	return lines
}

// relativeImport is the path from a file to target at the output's root,
// such as ./../../index, as Import::relativePathFromFile writes it.
func relativeImport(file, target string) string {
	depth := strings.Count(strings.TrimLeft(file, "/"), "/")

	return strings.TrimRight("./"+strings.TrimLeft(strings.Repeat("/..", depth), "/"), "/") + "/" + target
}
