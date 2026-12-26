// Package migrations checks the names of the SQL files in migrations/.
package migrations

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// migrationFile is what golang-migrate takes for a migration. It skips every other file without a word.
var migrationFile = regexp.MustCompile(`^([0-9]+)_.*\.(up|down)\.sql$`)

// numberProblems tells which of the files golang-migrate would skip, and which have the number of another one: it
// refuses to run any migration then.
func numberProblems(files []string) []string {
	files = slices.Sorted(slices.Values(files))
	var problems []string
	users := map[string]string{} // the file that has a number and a direction
	for _, file := range files {
		if !strings.HasSuffix(file, ".sql") {
			continue
		}
		m := migrationFile.FindStringSubmatch(file)
		if m == nil {
			problems = append(problems, fmt.Sprintf("%s is skipped; name it <number>_<name>.up.sql or .down.sql", file))
			continue
		}
		number, err := strconv.ParseUint(m[1], 10, 63)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", file, err))
			continue
		}
		key := fmt.Sprint(number, m[2])
		if other, taken := users[key]; taken {
			problems = append(problems, fmt.Sprintf("%s and %s have the same number; give the one that came later the next free number", other, file))
			continue
		}
		users[key] = file
	}
	return problems
}

func TestEveryMigrationHasANumberOfItsOwn(t *testing.T) {
	entries, err := os.ReadDir("../../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	if len(files) == 0 {
		t.Fatal("no migrations found")
	}
	for _, problem := range numberProblems(files) {
		t.Error("migrations/" + problem)
	}
}

func TestNumberProblems(t *testing.T) {
	for name, c := range map[string]struct {
		files []string
		want  []string // a part of each problem
	}{
		"numbers of their own": {files: []string{"000001_users.up.sql", "000001_users.down.sql", "000002_teams.up.sql", "README.md"}},
		"the same number in both directions": {
			files: []string{"000007_teams.up.sql", "000007_teams.down.sql", "000007_users.up.sql", "000007_users.down.sql"},
			want: []string{
				"000007_teams.down.sql and 000007_users.down.sql have the same number",
				"000007_teams.up.sql and 000007_users.up.sql have the same number",
			},
		},
		"written with other zeros": {
			files: []string{"000007_teams.up.sql", "7_users.up.sql"},
			want:  []string{"000007_teams.up.sql and 7_users.up.sql have the same number"},
		},
		"names that are skipped": {
			files: []string{"000007-teams.up.sql", "000008_users.sql"},
			want:  []string{"000007-teams.up.sql is skipped", "000008_users.sql is skipped"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := numberProblems(c.files)
			if len(got) != len(c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			for i := range got {
				if !strings.Contains(got[i], c.want[i]) {
					t.Errorf("got %q, want %q", got[i], c.want[i])
				}
			}
		})
	}
}
