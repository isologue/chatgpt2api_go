package core

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestReadConsoleQueryAccountSort(t *testing.T) {
	for _, tc := range []struct{ query, sort, order string }{{"", "id", "asc"}, {"?sort=score&order=desc", "score", "desc"}, {"?sort=verified_at&order=asc", "verified_at", "asc"}, {"?sort=imported_at&order=desc", "imported_at", "desc"}} {
		q, err := readConsoleQuery(httptest.NewRequest("GET", "/admin/accounts"+tc.query, nil))
		if err != nil || q.Sort != tc.sort || q.Order != tc.order {
			t.Fatalf("%s: %+v %v", tc.query, q, err)
		}
	}
	for _, query := range []string{"?sort=invalid", "?sort=score&order=sideways"} {
		if _, err := readConsoleQuery(httptest.NewRequest("GET", "/admin/accounts"+query, nil)); err == nil {
			t.Fatalf("accepted invalid sorting %s", query)
		}
	}
}

func TestPostgresAccountSortKeysetPagination(t *testing.T) {
	pg, ctx := accountTestDB(t)
	accounts := testAccounts(7)
	for i := range accounts {
		accounts[i].ID = fmt.Sprintf("sort-%d", i)
		accounts[i].Email = accounts[i].ID + "@example.invalid"
		accounts[i].Score = (i * 3) % 4
	}
	if _, err := pg.InsertManagedAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	stamps := []any{"2026-12-01T00:00:00Z", nil, "2026-12-03T00:00:00Z", "2026-12-02T00:00:00Z", nil, "2026-12-01T00:00:00Z", "2026-12-04T00:00:00Z"}
	for i, a := range accounts {
		if _, err := pg.db.Exec(ctx, "UPDATE core_accounts SET imported_at=$2::timestamptz,data=jsonb_set(data,'{verified_at}',COALESCE(to_jsonb($3::text),'null'::jsonb)) WHERE id=$1", a.ID, stamps[i], stamps[i]); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		sort, order string
		want        []string
	}{{"score", "asc", []string{"sort-0", "sort-4", "sort-3", "sort-2", "sort-6", "sort-1", "sort-5"}}, {"score", "desc", []string{"sort-5", "sort-1", "sort-6", "sort-2", "sort-3", "sort-4", "sort-0"}}, {"verified_at", "asc", []string{"sort-0", "sort-5", "sort-3", "sort-2", "sort-6", "sort-1", "sort-4"}}, {"verified_at", "desc", []string{"sort-6", "sort-2", "sort-3", "sort-5", "sort-0", "sort-4", "sort-1"}}, {"imported_at", "asc", []string{"sort-0", "sort-5", "sort-3", "sort-2", "sort-6", "sort-1", "sort-4"}}, {"imported_at", "desc", []string{"sort-6", "sort-2", "sort-3", "sort-5", "sort-0", "sort-4", "sort-1"}}}
	for _, tc := range cases {
		q := consoleQuery{Limit: 2, Sort: tc.sort, Order: tc.order}
		got := []string{}
		for pages := 0; pages < 8; pages++ {
			data, err := pg.ConsoleAccounts(ctx, q)
			if err != nil {
				t.Fatalf("%s/%s query: %v", tc.sort, tc.order, err)
			}
			items := data["items"].([]map[string]any)
			for _, item := range items {
				got = append(got, item["id"].(string))
			}
			q.Cursor = data["next_cursor"].(string)
			if q.Cursor == "" {
				break
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s/%s ordering or keyset pagination mismatch: got %v want %v", tc.sort, tc.order, got, tc.want)
		}
	}
	page, err := pg.ConsoleAccounts(ctx, consoleQuery{Limit: 2, Sort: "score", Order: "asc"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pg.ConsoleAccounts(ctx, consoleQuery{Limit: 2, Sort: "score", Order: "desc", Cursor: page["next_cursor"].(string)}); err == nil {
		t.Fatal("accepted cursor from another sort direction")
	}
	if _, err = pg.ConsoleAccounts(ctx, consoleQuery{Limit: 2, Sort: "verified_at", Order: "asc", Cursor: encodeConsoleCursor(accountListCursor{ID: "sort-0", Sort: "verified_at", Order: "asc", Value: "invalid"})}); err == nil {
		t.Fatal("accepted malformed timestamp cursor")
	}
}
