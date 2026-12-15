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
	if missing != 0 || c.Running != 1 || c.Awaiting != 1 || c.NoRun != 0 || c.Total != 5 || c.Final != 3 || c.Partial != 1 || c.Timed != 2 || *c.Average != 90000 || *c.Median != 90000 {
		t.Fatalf("summary %+v", c)
	}
	final, _ := studyOutcomes(items, runs, true, false)
	if !final["z-4"].final || final["z-4"].solved {
		t.Fatal("final negative")
	}
	bad, n := studyOutcomes(append(items, items[0]), runs, true, false)
	if n == 0 || bad["z-1"].solved {
		t.Fatal("duplicate identity")
	}
}
