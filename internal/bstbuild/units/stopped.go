package units

const (
	// Stopped is the file in the state of the stand-in with a [Command] on each line: those
	// of Make that it ended, as these need a program that it doesn't have.
	Stopped = "stopped"
	// NotStopped is the one that exists if something else needed such a program.
	NotStopped = "not_stopped"
)

// Command is what a process ran. The names are those of build-tracer.
type Command struct {
	Directory string   `json:"cwd"`
	Arguments []string `json:"argv"`
}
