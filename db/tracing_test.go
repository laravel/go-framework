package db

import "testing"

func TestStatementTarget(t *testing.T) {
	cases := []struct {
		name           string
		sql            string
		wantOp         string
		wantCollection string
		wantSpan       string
	}{
		{
			name:           "select with quoted table",
			sql:            `select "orders".* from "orders" where "orders"."id" = $1 limit 1`,
			wantOp:         "SELECT",
			wantCollection: "orders",
			wantSpan:       "SELECT orders",
		},
		{
			name:           "select with backtick schema-qualified table",
			sql:            "SELECT * FROM `app`.`orders` WHERE `id` = ?",
			wantOp:         "SELECT",
			wantCollection: "app.orders",
			wantSpan:       "SELECT app.orders",
		},
		{
			name:           "select with schema-qualified double-quoted table",
			sql:            `select * from "public"."orders"`,
			wantOp:         "SELECT",
			wantCollection: "public.orders",
			wantSpan:       "SELECT public.orders",
		},
		{
			name:           "select skips FROM inside function and subquery and string",
			sql:            `SELECT 'from fake', EXTRACT(YEAR FROM created_at), (SELECT count(*) FROM "items") FROM "orders" WHERE id = $1`,
			wantOp:         "SELECT",
			wantCollection: "orders",
			wantSpan:       "SELECT orders",
		},
		{
			name:           "select with postgres ONLY",
			sql:            `SELECT * FROM ONLY "orders"`,
			wantOp:         "SELECT",
			wantCollection: "orders",
			wantSpan:       "SELECT orders",
		},
		{
			name:           "select without table",
			sql:            `select ? as title`,
			wantOp:         "SELECT",
			wantCollection: "",
			wantSpan:       "SELECT",
		},
		{
			name:           "select from subquery omits collection",
			sql:            `select * from (select * from "orders") as sub`,
			wantOp:         "SELECT",
			wantCollection: "",
			wantSpan:       "SELECT",
		},
		{
			name:           "select from table-valued function omits collection",
			sql:            `select * from generate_series(1, 10)`,
			wantOp:         "SELECT",
			wantCollection: "",
			wantSpan:       "SELECT",
		},
		{
			name:           "insert into table",
			sql:            `insert into "jobs" ("queue", "payload") values ($1, $2)`,
			wantOp:         "INSERT",
			wantCollection: "jobs",
			wantSpan:       "INSERT jobs",
		},
		{
			name:           "sqlite insert or replace",
			sql:            `insert or replace into "cache" ("key", "value") values (?, ?)`,
			wantOp:         "INSERT",
			wantCollection: "cache",
			wantSpan:       "INSERT cache",
		},
		{
			name:           "mysql insert ignore",
			sql:            "INSERT IGNORE INTO `jobs` (`queue`) VALUES (?)",
			wantOp:         "INSERT",
			wantCollection: "jobs",
			wantSpan:       "INSERT jobs",
		},
		{
			name:           "replace into",
			sql:            `REPLACE INTO "sessions" ("id") VALUES (?)`,
			wantOp:         "REPLACE",
			wantCollection: "sessions",
			wantSpan:       "REPLACE sessions",
		},
		{
			name:           "update table",
			sql:            `update "workflow_runs" set "status" = $1 where "id" = $2`,
			wantOp:         "UPDATE",
			wantCollection: "workflow_runs",
			wantSpan:       "UPDATE workflow_runs",
		},
		{
			name:           "update with modifier and only",
			sql:            `UPDATE ONLY "orders" SET status = $1`,
			wantOp:         "UPDATE",
			wantCollection: "orders",
			wantSpan:       "UPDATE orders",
		},
		{
			name:           "delete from table",
			sql:            `delete from "workflow_waits" where "run_id" in ($1)`,
			wantOp:         "DELETE",
			wantCollection: "workflow_waits",
			wantSpan:       "DELETE workflow_waits",
		},
		{
			name:           "truncate table",
			sql:            `TRUNCATE TABLE "sessions"`,
			wantOp:         "TRUNCATE",
			wantCollection: "sessions",
			wantSpan:       "TRUNCATE sessions",
		},
		{
			name:           "merge into table",
			sql:            `MERGE INTO "orders" USING "staging" ON orders.id = staging.id`,
			wantOp:         "MERGE",
			wantCollection: "orders",
			wantSpan:       "MERGE orders",
		},
		{
			name:           "create table if not exists",
			sql:            `CREATE TABLE IF NOT EXISTS "users" ("id" integer primary key)`,
			wantOp:         "CREATE",
			wantCollection: "users",
			wantSpan:       "CREATE users",
		},
		{
			name:           "table with several escaped quotes",
			sql:            `select * from "a""b""c"`,
			wantOp:         "SELECT",
			wantCollection: `a"b"c`,
			wantSpan:       `SELECT a"b"c`,
		},
		{
			name:           "create index omits collection",
			sql:            `CREATE INDEX "orders_tenant_idx" ON "orders" ("tenant")`,
			wantOp:         "CREATE",
			wantCollection: "",
			wantSpan:       "CREATE",
		},
		{
			name:           "alter table",
			sql:            `ALTER TABLE "users" ADD COLUMN "bio" text`,
			wantOp:         "ALTER",
			wantCollection: "users",
			wantSpan:       "ALTER users",
		},
		{
			name:           "drop table if exists",
			sql:            `DROP TABLE IF EXISTS "temp_imports"`,
			wantOp:         "DROP",
			wantCollection: "temp_imports",
			wantSpan:       "DROP temp_imports",
		},
		{
			name:           "cte before update",
			sql:            `WITH stale AS (SELECT id FROM "jobs" WHERE attempts > 3) DELETE FROM "jobs" WHERE id IN (SELECT id FROM stale)`,
			wantOp:         "DELETE",
			wantCollection: "jobs",
			wantSpan:       "DELETE jobs",
		},
		{
			name:           "leading comments and parentheses",
			sql:            "/* load orders */\n-- primary lookup\n(SELECT * FROM \"orders\")",
			wantOp:         "SELECT",
			wantCollection: "orders",
			wantSpan:       "SELECT orders",
		},
		{
			name:           "commit has no table",
			sql:            `COMMIT`,
			wantOp:         "COMMIT",
			wantCollection: "",
			wantSpan:       "COMMIT",
		},
		{
			name:           "empty sql falls back to system",
			sql:            `   `,
			wantOp:         "",
			wantCollection: "",
			wantSpan:       "postgresql",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op, col := statementTarget(tc.sql)
			if op != tc.wantOp || col != tc.wantCollection {
				t.Errorf("statementTarget(%q) = (%q, %q), want (%q, %q)", tc.sql, op, col, tc.wantOp, tc.wantCollection)
			}
			if got := spanName(op, col, "postgresql"); got != tc.wantSpan {
				t.Errorf("spanName(%q, %q, postgresql) = %q, want %q", op, col, got, tc.wantSpan)
			}
		})
	}
}
