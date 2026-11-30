package batch

import "time"

// Custody is who a member waits on: one fact, with one value at a time. It
// decides whether its turn's end wakes its driver and whether its driver may
// act on it, and every reader asks the value those two questions, or
// switches on it, rather than testing a flag of its own: five readers tested
// "parked" by hand, and a second flag beside it would have had each forget
// the other.
type Custody int

const (
	// Driven: its next step is its driver's to decide.
	Driven Custody = iota
	// Parked: its driver waits for something on record, and wakes no one for
	// it until then.
	Parked
	// Yielded: its owner has it, until the driver takes it back on their word.
	Yielded

	custodies // how many there are
)

// Custodies is every value, for a test to walk.
func Custodies() []Custody {
	out := make([]Custody, custodies)
	for i := range out {
		out[i] = Custody(i)
	}
	return out
}

// rules say what each value means; a value without a row has no name, which
// TestEveryCustodyIsDeclared fails on.
var rules = [custodies]struct {
	name  string
	wakes bool
	acts  bool
}{
	Driven:  {name: "driven", wakes: true, acts: true},
	Parked:  {name: "parked", acts: true},
	Yielded: {name: "yielded"},
}

func (c Custody) String() string { return rules[c].name }

// Wakes says a turn's end wakes the driver.
func (c Custody) Wakes() bool { return rules[c].wakes }

// Acts says the driver may act on it: type into it, answer it, close it, or
// arm its wake.
func (c Custody) Acts() bool { return rules[c].acts }

// Stand is a member's custody with what its record says of it.
type Stand struct {
	Custody
	Why string    // why it is parked or yielded; "" while driven
	At  time.Time // since when, so what Why says can be read against what happened since
	// Until is when a park's driver should look at it again; zero when the
	// park named no time.
	Until time.Time
}
