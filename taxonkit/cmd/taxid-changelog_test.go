package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Old events must retain the labels and lineage of their source archive,
// even after an ancestor is renamed or a deleted or merged TaxId returns.
func TestChangelogHistoricalLineage(t *testing.T) {
	dir := t.TempDir()
	type node struct {
		id, parent uint32
		name, rank string
	}
	archive := func(version string, nodes []node, merged, deleted string) {
		t.Helper()
		d := filepath.Join(dir, version)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		var names, tree strings.Builder
		for _, n := range nodes {
			fmt.Fprintf(&tree, "%d\t|\t%d\t|\t%s\t|\n", n.id, n.parent, n.rank)
			if n.name != "" {
				fmt.Fprintf(&names, "%d\t|\t%s\t|\t\t|\tscientific name\t|\n", n.id, n.name)
			}
		}
		for file, text := range map[string]string{
			"names.dmp": names.String(), "nodes.dmp": tree.String(),
			"merged.dmp": merged, "delnodes.dmp": deleted,
		} {
			if err := os.WriteFile(filepath.Join(d, file), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	alpha := node{2, 1, "Alpha", "genus"}
	leaf := node{3, 2, "Leaf", "species"}
	other := node{4, 2, "Other", "species"}
	archive("a", []node{alpha, leaf, other}, "", "")
	archive("b", []node{{2, 1, "Beta", "genus"}, {3, 2, "Tip", "strain"}}, "4\t|\t3\t|\n8\t|\t3\t|\n", "")
	archive("c", []node{{2, 1, "", "genus"}, other}, "", "3\t|\n")
	archive("d", []node{alpha, leaf, other}, "", "")
	archive("e", []node{alpha, other, {3, 4, "Leaf", "species"}}, "", "")
	// Reparent at the same depth and rename in the same archive. The last
	// scientific name for TaxId 3 wins without changing archive e's name.
	archive("f", []node{alpha, other, {5, 2, "Side", "genus"},
		{3, 5, "Leaf", "species"}, {3, 5, "Leaf, moved", "species"}}, "", "")

	path := filepath.Join(dir, "log.csv")
	createChangelog(Config{OutFile: path}, dir, []string{"b", "d", "a", "c", "e", "f"})
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "3,") || strings.HasPrefix(line, "4,") {
			got = append(got, line)
		}
	}
	want := `3,a,NEW,,Leaf,species,Alpha;Leaf,2;3
3,b,ABSORB,4;8,Tip,strain,Beta;Tip,2;3
3,b,CHANGE_NAME,,Tip,strain,Beta;Tip,2;3
3,b,CHANGE_RANK,,Tip,strain,Beta;Tip,2;3
3,b,CHANGE_LIN_LIN,,Tip,strain,Beta;Tip,2;3
3,c,DELETE,,Tip,strain,Beta;Tip,2;3
3,d,REUSE_DEL,,Leaf,species,Alpha;Leaf,2;3
3,e,CHANGE_LIN_LEN,,Leaf,species,Alpha;Other;Leaf,2;4;3
3,f,CHANGE_NAME,,"Leaf, moved",species,"Alpha;Side;Leaf, moved",2;5;3
3,f,CHANGE_LIN_TAX,,"Leaf, moved",species,"Alpha;Side;Leaf, moved",2;5;3
4,a,NEW,,Other,species,Alpha;Other,2;4
4,b,MERGE,3,Other,species,Alpha;Other,2;4
4,c,REUSE_MER,,Other,species,;Other,2;4
4,d,CHANGE_LIN_LIN,,Other,species,Alpha;Other,2;4
`
	if rows := strings.Join(got, ""); rows != want {
		t.Fatalf("historical rows:\n%s\nwant:\n%s", rows, want)
	}
}
