package protocol

// THE SERVERS THE AGENT LEFT RUNNING, for the person.
//
// run_command's keep_running (daemon/bgprocess.go) starts a dev server and
// keeps it; until 2026-12-30 only the model could list or stop one. The owner,
// with a server running and no way to see or reach it: "when the local server
// starts, if the user clicks on it then it must redirect to it".
//
// ASKED, NOT SENT. A client asks after a command ran, and every few seconds
// while a server of its own is running, so nothing is pushed into a turn's
// stream and an older client is never sent what it does not know.

// FeatureDevServers: DevServersRequest is understood.
const FeatureDevServers = "dev_servers"

// What a DevServersRequest asks for.
const (
	DevServersList    = "list"
	DevServersStop    = "stop"
	DevServersRestart = "restart"
)

// DevServersRequest lists, stops or restarts what run_command keep_running
// started in this project.
type DevServersRequest struct {
	ProtocolVersion int `json:"protocol_version"`

	// DevServers is the discriminator, like RulesRequest.Rules.
	DevServers bool `json:"dev_servers"`

	// Action is DevServersList (also what empty means), DevServersStop or
	// DevServersRestart.
	Action string `json:"action,omitempty"`

	// ID is the one to stop or restart (DevServer.ID); "all" stops every one.
	ID string `json:"id,omitempty"`
}

// DevServersResponse is every one the daemon remembers, as it now stands.
type DevServersResponse struct {
	ProtocolVersion int         `json:"protocol_version"`
	Servers         []DevServer `json:"servers"`

	// Error, when set, is why the action was not done. Written for the user.
	Error string `json:"error,omitempty"`
}

// DevServer is one command left running.
type DevServer struct {
	// ID is what the model and the person both call it ("s1"). A restart
	// keeps it.
	ID      string `json:"id"`
	Command string `json:"command"`
	// Dir is the folder it runs in, as the person would write it.
	Dir string `json:"dir"`

	// URL is the address it answers on, "" while it is not known. Always
	// http or https on localhost.
	URL string `json:"url,omitempty"`
	// Page says a browser gets a page there: it answered a GET of URL with
	// HTML. A database or an API has an address and no page.
	Page bool `json:"page,omitempty"`

	Running  bool `json:"running"`
	Stopped  bool `json:"stopped,omitempty"` // ended by a stop, not by itself
	ExitCode int  `json:"exit_code,omitempty"`

	// StartedMS is when it was first started, in milliseconds since 1970, and
	// does not change on a restart: with ID it names one server for good.
	StartedMS int64 `json:"started_ms"`

	// ClientPID is the app whose question started it (PromptExtras.ClientPID).
	ClientPID int `json:"client_pid,omitempty"`
	// Agent says a swarm worker started it, to test its own copy.
	Agent bool `json:"agent,omitempty"`

	// Network says other devices on this computer's network can open it.
	Network bool `json:"network,omitempty"`

	// LogPath is the file its output is written to.
	LogPath string `json:"log_path,omitempty"`
}
