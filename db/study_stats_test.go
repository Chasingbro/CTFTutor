package db

import "testing"

func TestStudyIntervals(t *testing.T) {
	yes, no := true, false
	ms := func(v int64) *int64 { return &v }
	items := []studyItem{{"z-1", "Math", &yes, 0}, {"z-2", "math", &yes, 0}, {"z-3", "math", &no, 1}, {"z-4", "math", &no, 0}, {"z-5", "math", &yes, 0}}
	runs := []studyWorker{
		{Key: "chal:z-1", Millis: ms(60000)}, {Key: "z-1", Millis: ms(120000)}, {Key: "z-2", Millis: ms(40000)},
		{Key: "z-2"}, {Key: "z-4", Running: true}, {Key: "z-5", Millis: ms(0)},
	}
	out, missing := studyOutcomes(items, runs, false, false)
	var c StudyCounts
	for _, o := range out {
		c.add(o)
	}
	c.finish()
	if missing.invalid != 0 || missing.unassigned.Records != 0 || c.Running != 1 || c.Awaiting != 1 || c.NoRun != 0 || c.Total != 5 || c.Final != 3 || c.Partial != 1 || c.Timed != 2 || *c.Average != 90000 || *c.Median != 90000 {
		t.Fatalf("summary %+v", c)
	}
	final, _ := studyOutcomes(items, runs, true, false)
	if !final["z-4"].final || final["z-4"].solved {
		t.Fatal("final negative")
	}
	bad, n := studyOutcomes(append(items, items[0]), runs, true, false)
	if n.invalid == 0 || bad["z-1"].solved {
		t.Fatal("duplicate identity")
	}
}

func TestStudyUnassignedDoesNotEraseOtherMeasurements(t *testing.T) {
	yes := true
	ms := func(v int64) *int64 { return &v }
	items := []studyItem{{"A-1", "math", &yes, 0}, {"A-2", "math", &yes, 0}, {"A-3", "math", &yes, 0}, {"A-4", "math", &yes, 0}, {"A-4", "math", &yes, 0}, {"A-5", "math", &yes, 0}}
	workers := []studyWorker{
		{Key: "chal:a-1", Millis: ms(1000)}, {Key: "a-1", Millis: ms(2000)},
		{Key: "a-2", Millis: ms(500)}, {Key: "a-2", Running: true, Millis: ms(1)},
		{Key: "task:1", Millis: ms(9000)}, {Key: ""}, {Key: "a-4", Millis: ms(0)},
		{Key: "a-5", Millis: ms(0)},
	}
	out, gaps := studyOutcomes(items, workers, false, false)
	var c StudyCounts
	for _, o := range out {
		c.add(o)
	}
	c.finish()
	if c.Total != 4 || c.Timed != 2 || *c.Average != 1500 || *c.Median != 1500 || !out["a-5"].included() {
		t.Fatalf("invalid summary %+v", c)
	}
	u := gaps.unassigned
	if gaps.invalid != 1 || u.Records != 3 || u.Measured != 2 || *u.KnownMS != 9000 {
		t.Fatalf("invalid gaps %+v", gaps)
	}
	o := out["a-2"]
	if o.included() || !o.active || o.timing.Measured != 1 || *o.timing.KnownMS != 500 || out["a-3"].timing.KnownMS != nil {
		t.Fatal("missing, partial and zero must differ")
	}
}
