package cluster

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/managedplatform"
)

func TestPostgresAdminCommandsFixTheSearchPath(t *testing.T) {
	want := []string{"env", "PGOPTIONS=-c search_path=pg_catalog,pg_temp", "psql", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "app", "-c", "SELECT 1"}
	if got := postgresAdminQuery("postgres", "app", "SELECT 1"); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

var postgresClientPrograms = []string{"psql", "pg_dump", "pg_dumpall", "pg_restore"}
var platformDataRead = regexp.MustCompile(`FROM (ONLY )?(auth|storage)\.`)

type postgresAdminUses struct {
	unpinned, administratorRestores, unguardedReads []string
}

// findPostgresAdminUses reports PostgreSQL client programs that are started
// without postgresAdminCommand, restores that run as an administrator, and
// queries that read a Supabase platform's data tables as an administrator.
func findPostgresAdminUses(t *testing.T, name string, source any) postgresAdminUses {
	t.Helper()
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var uses postgresAdminUses
	literals := func(expressions []ast.Expr) []string {
		values := []string{}
		for _, expression := range expressions {
			if literal, ok := expression.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				values = append(values, value)
			}
		}
		return values
	}
	command := func(position token.Pos, values []string, pinned bool) {
		at := files.Position(position).String()
		if len(values) == 0 || !slices.Contains(postgresClientPrograms, values[0]) {
			return
		}
		if !pinned {
			uses.unpinned = append(uses.unpinned, at)
		}
		if values[0] == "pg_restore" {
			uses.administratorRestores = append(uses.administratorRestores, at)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CompositeLit:
			command(n.Pos(), literals(n.Elts), false)
		case *ast.CallExpr:
			if function, ok := n.Fun.(*ast.Ident); ok && function.Name == "postgresAdminCommand" {
				command(n.Pos(), literals(n.Args), true)
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && platformDataRead.MatchString(n.Value) {
				uses.unguardedReads = append(uses.unguardedReads, files.Position(n.Pos()).String())
			}
		}
		return true
	})
	return uses
}

func clusterPostgresAdminUses(t *testing.T) postgresAdminUses {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var all postgresAdminUses
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		uses := findPostgresAdminUses(t, entry.Name(), nil)
		all.unpinned = append(all.unpinned, uses.unpinned...)
		all.administratorRestores = append(all.administratorRestores, uses.administratorRestores...)
		all.unguardedReads = append(all.unguardedReads, uses.unguardedReads...)
	}
	return all
}

func TestPostgresAdminUseDetection(t *testing.T) {
	uses := findPostgresAdminUses(t, "sample.go", `package sample
var a = []string{"psql", "-U", "postgres"}
var b = postgresAdminCommand("pg_restore", "-U", "postgres", "--clean")
var c = "SELECT count(*) FROM auth.users"
var d = postgresAdminCommand("pg_dump", "-U", "postgres")
var e = []string{"mysqldump", "app"}`)
	if len(uses.unpinned) != 1 || len(uses.administratorRestores) != 1 || len(uses.unguardedReads) != 1 {
		t.Fatalf("unsafe uses were not recognised: %+v", uses)
	}
}

func TestPostgresAdminProgramsAlwaysFixTheSearchPath(t *testing.T) {
	if uses := clusterPostgresAdminUses(t); len(uses.unpinned) != 0 {
		t.Fatalf("start these through postgresAdminCommand: %v", uses.unpinned)
	}
}

// A Supabase restore replays an archive that the platform's owner wrote, and
// recovery reads the owner's tables, both as an administrative role. The
// release gate must stay closed until neither is true.
func TestSupabaseReleaseStaysClosedWhileRecoveryTrustsTenantSQL(t *testing.T) {
	uses := clusterPostgresAdminUses(t)
	if err := supabaseReleaseBlockers(managedplatform.SupabaseReleaseQualified(), uses); err != "" {
		t.Fatal(err)
	}
	unsafe := postgresAdminUses{administratorRestores: []string{"restore"}}
	if supabaseReleaseBlockers(true, unsafe) == "" || supabaseReleaseBlockers(true, postgresAdminUses{unguardedReads: []string{"read"}}) == "" {
		t.Fatal("an open release gate was accepted with unsafe recovery")
	}
	if supabaseReleaseBlockers(false, unsafe) != "" || supabaseReleaseBlockers(true, postgresAdminUses{}) != "" {
		t.Fatal("the release gate check refuses a safe state")
	}
}

func supabaseReleaseBlockers(qualified bool, uses postgresAdminUses) string {
	if !qualified || len(uses.administratorRestores)+len(uses.unguardedReads) == 0 {
		return ""
	}
	return "SupabaseReleaseQualified must stay false: recovery restores an archive as an administrator at " + strings.Join(uses.administratorRestores, ", ") + " and reads tenant tables as an administrator at " + strings.Join(uses.unguardedReads, ", ")
}
