package output

const SchemaVersion = "1"

// Envelope is the uniform machine-readable response contract written to stdout.
type Envelope struct {
	SchemaVersion string     `json:"schemaVersion"`
	OK            bool       `json:"ok"`
	Data          any        `json:"data,omitempty"`
	Error         *ErrorBody `json:"error,omitempty"`
	Meta          *Meta      `json:"meta,omitempty"`
}

type ErrorBody struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	ExitCode int    `json:"exitCode"`
	Details  any    `json:"details,omitempty"`
}

type UpdateNotice struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	UpgradeCommand string `json:"upgradeCommand"`
	Message        string `json:"message"`
}

type Meta struct {
	RequestID string        `json:"requestId,omitempty"`
	Profile   string        `json:"profile,omitempty"`
	Command   string        `json:"command,omitempty"`
	DryRun    bool          `json:"dryRun,omitempty"`
	Update    *UpdateNotice `json:"update,omitempty"`
}
