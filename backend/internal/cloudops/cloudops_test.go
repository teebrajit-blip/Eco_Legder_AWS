package cloudops

import (
	"context"
	"testing"
)

func TestNewFromEnvDisabledByDefault(t *testing.T) {
	t.Setenv("AUDIT_S3_BUCKET", "")
	t.Setenv("SNS_TOPIC_ARN", "")
	t.Setenv("CLOUDWATCH_METRICS_NAMESPACE", "")
	o := NewFromEnv(context.Background())
	if o.Enabled() {
		t.Fatal("expected integrations disabled when env vars are unset")
	}
	// All operations must be safe no-ops when disabled.
	if err := o.ArchiveBytes(context.Background(), "k", "text/csv", []byte("x")); err != nil {
		t.Fatalf("ArchiveBytes no-op: %v", err)
	}
	if err := o.ArchiveJSON(context.Background(), "k.json", map[string]int{"a": 1}); err != nil {
		t.Fatalf("ArchiveJSON no-op: %v", err)
	}
	if err := o.Notify(context.Background(), "subj", "msg"); err != nil {
		t.Fatalf("Notify no-op: %v", err)
	}
	if err := o.PutMetrics(context.Background(), []Metric{{Name: "RunCompleted", Value: 1, Unit: "Count"}}); err != nil {
		t.Fatalf("PutMetrics no-op: %v", err)
	}
}

func TestNilOpsSafe(t *testing.T) {
	var o *Ops
	if o.Enabled() {
		t.Fatal("nil Ops should be disabled")
	}
	if err := o.ArchiveBytes(context.Background(), "k", "text/csv", nil); err != nil {
		t.Fatal(err)
	}
	if err := o.ArchiveJSON(context.Background(), "k", nil); err != nil {
		t.Fatal(err)
	}
	if err := o.Notify(context.Background(), "s", "m"); err != nil {
		t.Fatal(err)
	}
	if err := o.PutMetrics(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestKeyPrefix(t *testing.T) {
	o := &Ops{Prefix: "ecoledger"}
	if got := o.key("uploads/batches/a.csv"); got != "ecoledger/uploads/batches/a.csv" {
		t.Fatalf("unexpected key %q", got)
	}
	o2 := &Ops{}
	if got := o2.key("runs/run-000001.json"); got != "runs/run-000001.json" {
		t.Fatalf("unexpected key %q", got)
	}
}
