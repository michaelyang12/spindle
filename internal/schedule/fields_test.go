package schedule

import "testing"

func TestStatusFields(t *testing.T) {
	st := Status{RunInterval: "3600 seconds", Runs: "4", LastExitCode: "78: Function not implemented"}
	if n := st.IntervalSeconds(); n == nil || *n != 3600 {
		t.Errorf("interval = %v", n)
	}
	if n := st.RunCount(); n == nil || *n != 4 {
		t.Errorf("runs = %v", n)
	}
	if n := st.LastExit(); n == nil || *n != 78 {
		t.Errorf("last exit = %v", n)
	}
	never := Status{LastExitCode: "(never exited)"}
	if never.LastExit() != nil || never.RunCount() != nil || never.IntervalSeconds() != nil {
		t.Errorf("never exited: %v %v %v", never.LastExit(), never.RunCount(), never.IntervalSeconds())
	}
}
