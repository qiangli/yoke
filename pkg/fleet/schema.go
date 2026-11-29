package fleet

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type schemaField struct {
	Path        string `json:"path"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

func nounType(noun string) reflect.Type {
	k, _ := kindByName(noun)
	return k.Type
}

func schemaFields(noun string) []schemaField {
	var fields []schemaField
	walkSchema(nounType(noun), "", &fields)
	sort.Slice(fields, func(i, j int) bool { return fields[i].Path < fields[j].Path })
	return fields
}

func walkSchema(t reflect.Type, prefix string, out *[]schemaField) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("schema") == "-" {
			continue
		}
		name := yamlName(f)
		if name == "" || name == "-" {
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		*out = append(*out, schemaField{Path: path, Type: schemaType(f.Type), Description: f.Tag.Get("doc")})

		child := indirectType(f.Type)
		switch child.Kind() {
		case reflect.Struct:
			walkSchema(child, path, out)
		case reflect.Slice:
			elem := indirectType(child.Elem())
			*out = append(*out, schemaField{Path: path + ".<index>", Type: schemaType(child.Elem()), Description: "list element"})
			if elem.Kind() == reflect.Struct {
				walkSchema(elem, path+".<index>", out)
				if _, ok := namedIdentityField(elem); ok {
					*out = append(*out, schemaField{Path: path + ".name=<value>", Type: schemaType(child.Elem()), Description: "named list element"})
					walkSchema(elem, path+".name=<value>", out)
				}
			}
		case reflect.Map:
			elem := indirectType(child.Elem())
			*out = append(*out, schemaField{Path: path + ".<key>", Type: schemaType(child.Elem()), Description: "map value"})
			if elem.Kind() == reflect.Struct {
				walkSchema(elem, path+".<key>", out)
			}
		}
	}
}

func writeSchema(w io.Writer, noun string, asJSON bool) error {
	fields := schemaFields(noun)
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(fields)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PATH\tTYPE\tMEANING")
	for _, f := range fields {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", f.Path, f.Type, f.Description)
	}
	return tw.Flush()
}

func newSchema(noun string) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:           "schema",
		Short:         "List fields accepted by --set, --unset, and --field",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeSchema(cmd.OutOrStdout(), noun, asJSON)
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return c
}
