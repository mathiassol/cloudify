package metrics

import (
	"testing"
	"time"
)

func TestDBRollupQueryPrune(t *testing.T) {
	d, err := OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	// One hour of minute points: cpu = minute index, pods "web" and "webapp".
	for i := 0; i < 60; i++ {
		ts := base.Add(time.Duration(i) * time.Minute).Unix()
		if err := d.Write(ts, map[string]float64{"node:cpu": float64(i), "pod:web:cpu": 1, "pod:webapp:cpu": 2}); err != nil {
			t.Fatal(err)
		}
		end := ts + 60
		if end%ResFive == 0 {
			_ = d.Rollup(ResFive, end)
		}
		if end%ResHour == 0 {
			_ = d.Rollup(ResHour, end)
		}
	}
	min, _ := d.Query("node:", ResMinute, base)
	if len(min["cpu"]) != 60 {
		t.Fatalf("minute points: %d", len(min["cpu"]))
	}
	five, _ := d.Query("node:", ResFive, base)
	if len(five["cpu"]) != 12 || five["cpu"][0].V != 2 || five["cpu"][0].T != base.Unix() {
		t.Fatalf("5-minute points: %+v", five["cpu"][:2])
	}
	hour, _ := d.Query("node:", ResHour, base)
	if len(hour["cpu"]) != 1 || hour["cpu"][0].V != 29.5 {
		t.Fatalf("hourly: %+v", hour["cpu"])
	}
	web, _ := d.Query("pod:web:", ResMinute, base)
	if len(web) != 1 || web["cpu"][0].V != 1 {
		t.Fatalf("pod web picked up other pods: %v", web)
	}
	if err := d.Forget("pod:web:"); err != nil {
		t.Fatal(err)
	}
	if web, _ := d.Query("pod:web:", ResMinute, base); len(web) != 0 {
		t.Fatal("forget")
	}
	if other, _ := d.Query("pod:webapp:", ResMinute, base); len(other["cpu"]) != 60 {
		t.Fatal("forget removed another pod")
	}
	if err := d.Prune(base.Add(30 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if min, _ := d.Query("node:", ResMinute, base); len(min["cpu"]) != 0 {
		t.Fatal("minute points survived pruning")
	}
	if five, _ := d.Query("node:", ResFive, base); len(five["cpu"]) != 12 {
		t.Fatal("5-minute points pruned too early")
	}
}

func TestRange(t *testing.T) {
	for name, res := range map[string]int{"": ResMinute, "24h": ResMinute, "7d": ResFive, "30d": ResHour} {
		if _, r, err := Range(name); err != nil || r != res {
			t.Errorf("%q: %d %v", name, r, err)
		}
	}
	if _, _, err := Range("1y"); err == nil {
		t.Error("1y accepted")
	}
}
