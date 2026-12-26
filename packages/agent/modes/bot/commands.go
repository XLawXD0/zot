package bot

import "strings"

const (
	CmdMenu        Command = 4
	CmdModel       Command = 5
	CmdSessions    Command = 6
	CmdNew         Command = 7
	CmdSession     Command = 8
	CmdClear       Command = 9
	CmdCompact     Command = 10
	CmdStudy       Command = 11
	CmdReasoning   Command = 12
	CmdFast        Command = 13
	CmdJail        Command = 14
	CmdUnjail      Command = 15
	CmdJump        Command = 16
	CmdBtw         Command = 17
	CmdSettings    Command = 18
	CmdLogout      Command = 19
	CmdReloadExt   Command = 20
	CmdSkills      Command = 21
	CmdTelegram    Command = 22
	CmdExit        Command = 23
	CmdLogin       Command = 24
	CmdLlama       Command = 25
	CmdSwarm       Command = 26
	CmdCallback    Command = 27
	CmdRename      Command = 28
	CmdAddProvider Command = 29
	CmdAddModel    Command = 30
	CmdQueue       Command = 31
)

func ParseCommandArgs(text string) (Command, []string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return 0, nil, false
	}
	var cmd Command
	switch strings.ToLower(fields[0]) {
	case "/start":
		cmd = CmdStart
	case "/help":
		cmd = CmdHelp
	case "/status":
		cmd = CmdStatus
	case "/stop":
		cmd = CmdStop
	case "/menu":
		cmd = CmdMenu
	case "/model":
		cmd = CmdModel
	case "/sessions":
		cmd = CmdSessions
	case "/new":
		cmd = CmdNew
	case "/session":
		cmd = CmdSession
	case "/clear":
		cmd = CmdClear
	case "/compact":
		cmd = CmdCompact
	case "/study":
		cmd = CmdStudy
	case "/reasoning":
		cmd = CmdReasoning
	case "/fast":
		cmd = CmdFast
	case "/jail":
		cmd = CmdJail
	case "/unjail":
		cmd = CmdUnjail
	case "/jump":
		cmd = CmdJump
	case "/btw":
		cmd = CmdBtw
	case "/settings":
		cmd = CmdSettings
	case "/logout":
		cmd = CmdLogout
	case "/reload-ext":
		cmd = CmdReloadExt
	case "/skills":
		cmd = CmdSkills
	case "/telegram", "/tg":
		cmd = CmdTelegram
	case "/exit":
		cmd = CmdExit
	case "/login":
		cmd = CmdLogin
	case "/llama":
		cmd = CmdLlama
	case "/swarm":
		cmd = CmdSwarm
	case "/rename":
		cmd = CmdRename
	case "/addprovider":
		cmd = CmdAddProvider
	case "/addmodel":
		cmd = CmdAddModel
	case "/queue":
		cmd = CmdQueue
	default:
		return 0, nil, false
	}
	return cmd, fields[1:], true
}

// ParseCommand recognizes the built-in slash commands shared by messaging
// adapters. Command names are case-insensitive, and trailing arguments do not
// affect recognition.
func ParseCommand(text string) (Command, bool) {
	cmd, _, ok := ParseCommandArgs(text)
	return cmd, ok
}

// IsStopCommand reports whether text should abort the active turn.
// Users often type plain "stop" rather than bot-style "/stop"; keep
// this intentionally narrow so normal prompts like "stop doing X"
// still go to the agent.
func IsStopCommand(text string) bool {
	return strings.EqualFold(strings.TrimSpace(text), "stop")
}
