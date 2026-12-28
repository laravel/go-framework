package workflow

import (
	"context"

	"go.laravel.com/schema"
)

// CreateTables creates the five tables used by the database workflow store:
// workflow_runs, workflow_steps, workflow_waits, workflow_resumes, and
// workflow_attributes. Register it directly in database/migrations/migrations.go:
//
//	{Name: "2026_01_01_000000_create_workflow_tables", Run: workflow.CreateTables}
func CreateTables(ctx context.Context) error {
	err := schema.Create(ctx, runsTable, func(table *schema.Blueprint) {
		table.String("id").Length(36).Primary()
		table.String("workflow")
		table.LongText("input")
		table.LongText("context")
		table.String("connection")
		table.String("queue")
		table.String("status").Length(16)
		table.LongText("output").Nullable()
		table.Text("error").Nullable()
		table.Timestamp("wake_at").Nullable()
		table.Timestamp("leased_until").Nullable()
		table.String("lease_token").Length(36).Nullable()
		table.Timestamp("created_at")
		table.Timestamp("finished_at").Nullable()
		table.String("unique_key").Nullable().Unique()
		table.String("retry_unique_key").Nullable()
		table.Boolean("purge_data").Default(false)

		table.Index("workflow", "id")
		table.Index("status", "wake_at")
		table.Index("finished_at")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, stepsTable, func(table *schema.Blueprint) {
		table.ID()
		table.String("run_id").Length(36)
		table.String("kind").Length(8)
		table.String("name")
		table.String("status").Length(16)
		table.Integer("tries")
		table.LongText("output").Nullable()
		table.Text("error").Nullable()
		table.Timestamp("wake_at").Nullable()
		table.Timestamp("started_at")
		table.Timestamp("finished_at").Nullable()

		table.Unique("run_id", "kind", "name")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, waitsTable, func(table *schema.Blueprint) {
		table.String("token").Primary()
		table.String("run_id").Length(36)
		table.Integer("number").Nullable()
		table.Timestamp("resumed_at").Nullable()

		table.Index("run_id")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, resumesTable, func(table *schema.Blueprint) {
		table.String("run_id").Length(36)
		table.String("token")
		table.BigInteger("number")
		table.LongText("value")
		table.Timestamp("created_at")

		table.Primary("run_id", "token", "number")
	})
	if err != nil {
		return err
	}

	return schema.Create(ctx, attributesTable, func(table *schema.Blueprint) {
		table.String("run_id").Length(36)
		table.String("name")
		table.String("value")

		table.Primary("run_id", "name")
		table.Index("name", "value")
	})
}
