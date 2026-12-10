package health

import (
	"context"
	"fmt"
)

// NavidromeCheck pings Navidrome as user. ping reports whether the login was
// rejected, and any error; navidrome.Client.Ping is the real one.
func NavidromeCheck(user string, ping func() (rejected bool, err error)) Check {
	return Check{
		Source: SourceNavidrome,
		Run: func(ctx context.Context) Result {
			rejected, err := ping()
			switch {
			case rejected:
				return Result{
					Status:  StatusDown,
					Message: fmt.Sprintf("Navidrome login for %s failed", user),
					Details: "Library checks and rescans are off until the login works. Check NAVIDROME_USER and NAVIDROME_PASSWORD.",
				}
			case err != nil:
				return Result{Status: StatusDown, Message: "Navidrome is unreachable", Details: err.Error()}
			}
			return Result{Status: StatusOK, Message: fmt.Sprintf("Navidrome reachable, logged in as %s", user)}
		},
	}
}
