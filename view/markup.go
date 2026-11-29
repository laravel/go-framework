package view

import (
	"encoding/json/v2"
	"fmt"
	"html/template"
	"maps"
	"slices"
	"strings"
)

// merge renders a component's attributes with its defaults: the class and
// style it's given add to the defaults, and any other attribute replaces
// its default. A true value renders the attribute's bare name, as in
// disabled, and false leaves it out. Values are escaped.
func merge(attrs, defaults map[string]any) template.HTMLAttr {
	merged := map[string]any{}
	maps.Copy(merged, defaults)
	for name, value := range attrs {
		if def, ok := merged[name]; ok && (name == "class" || name == "style") {
			separator := " "
			if name == "style" {
				separator = "; "
			}
			merged[name] = strings.TrimSuffix(fmt.Sprint(def), ";") + separator + fmt.Sprint(value)
			continue
		}
		merged[name] = value
	}

	var rendered []string
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		switch value := merged[name].(type) {
		case bool:
			if value {
				rendered = append(rendered, template.HTMLEscapeString(name))
			}
		default:
			rendered = append(rendered, template.HTMLEscapeString(name)+`="`+template.HTMLEscapeString(fmt.Sprint(value))+`"`)
		}
	}

	return template.HTMLAttr(strings.Join(rendered, " "))
}

// toJSON encodes value as JSON, for an attribute that a script reads, such
// as Alpine's x-data.
func toJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)

	return string(encoded), err
}

// mso wraps markup for Outlook on Windows in a conditional comment, which
// other mail clients skip. html/template drops the comments a view writes,
// so a view writes them with mso instead. The markup is written as it is,
// so give it only the view's own text, never data.
func mso(markup string) template.HTML {
	return template.HTML("<!--[if mso]>" + markup + "<![endif]-->")
}
