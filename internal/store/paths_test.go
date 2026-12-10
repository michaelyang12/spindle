package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRewritePaths(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := "/home/u/.local/share/spindlé"
	for _, f := range []string{root + "/plans/a.json", root + "/plansx/b.json", "/elsewhere/c.json", root + "/plans"} {
		if _, err := InsertPlanLog(ctx, db, &PlanLog{Action: "check", Hash: f, Plan: "{}", File: f, Status: "ok", State: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SaveJob(ctx, db, Job{Name: "j", Source: "{}", Definition: "{}", Hash: "h", File: root + "/jobs/j.json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertJobRun(ctx, db, JobRun{Job: "j", Result: "over_limit", ReviewFile: root + "/plans/job-j.json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertJobRun(ctx, db, JobRun{Job: "j", Result: "failed"}); err != nil {
		t.Fatal(err)
	}
	to := root + "/accounts/default"
	n, err := RewritePaths(ctx, db, root+"/plans", to+"/plans")
	if err != nil || n != 3 {
		t.Fatalf("plans: %d, %v", n, err)
	}
	if n, err := RewritePaths(ctx, db, root+"/jobs", to+"/jobs"); err != nil || n != 1 {
		t.Fatalf("jobs: %d, %v", n, err)
	}
	if n, err := RewritePaths(ctx, db, root+"/plans", to+"/plans"); err != nil || n != 0 {
		t.Fatalf("second run: %d, %v", n, err)
	}
	var files []string
	rows, err := db.QueryContext(ctx, `SELECT file FROM plan_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var f string
		rows.Scan(&f)
		files = append(files, f)
	}
	rows.Close()
	want := []string{to + "/plans/a.json", root + "/plansx/b.json", "/elsewhere/c.json", to + "/plans"}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("plan_log files = %q", files)
		}
	}
	var jobFile, review string
	db.QueryRowContext(ctx, `SELECT file FROM jobs`).Scan(&jobFile)
	db.QueryRowContext(ctx, `SELECT review_file FROM job_runs WHERE review_file IS NOT NULL`).Scan(&review)
	if jobFile != to+"/jobs/j.json" || review != to+"/plans/job-j.json" {
		t.Fatalf("job %q, review %q", jobFile, review)
	}
}
