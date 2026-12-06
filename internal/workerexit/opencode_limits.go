package workerexit

import "time"

// OpenCodeStartupLimit is the default deadline for the attached TUI to
// publish its readiness receipt; spawn reads it to floor the join wait. It
// lives outside the platform-tagged runtime so the spawn package, which reads
// it on every platform, also builds where the OpenCode adapter is unsupported.
const OpenCodeStartupLimit = 40 * time.Second
