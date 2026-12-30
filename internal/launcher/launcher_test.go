package launcher

import (
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

type launchCase struct {
	name string
	args string
}

// TestDesktopDataDirectoryStaysManaged keeps a desktop app inside the data
// directory that ties it to its profile. Everything after -- or the first
// native flag belongs to the app, including --profile.
func TestDesktopDataDirectoryStaysManaged(t *testing.T) {
	agents := "serverURL: https://agentz.example.invalid\nexternalAgents: [{desk: {provider: claude-desktop, clientID: id}}]"
	config := writeConfig(t, agents)
	cases := []launchCase{
		{name: "launcher profile", args: "launch --profile desk --user-data-dir=/x"},
		{
			name: "after the separator",
			args: "launch claude-desktop -- --profile missing --user-data-dir /x",
		},
		{
			name: "after a native flag",
			args: "launch claude-desktop --native --profile missing --user-data-dir",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			command := &cli.Command{
				Flags:    []cli.Flag{&cli.StringFlag{Name: "config"}, &cli.StringFlag{Name: "profile"}},
				Commands: []*cli.Command{{Name: "launch", SkipFlagParsing: true, Action: Run}},
			}
			args := append([]string{"agentz", "--config", config}, strings.Fields(test.args)...)
			err := command.Run(t.Context(), args)
			const want = "AgentZ manages the desktop data directory. Use --profile to select an agent"
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
		})
	}
}
