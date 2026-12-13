package acp

import (
	"fmt"
	"slices"

	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/sdk-go/pkg/acp"
	"github.com/genai-io/sdk-go/pkg/acp/protocol"
)

// Only prompt commands are supported: no TUI settings or process-global actions.
func (s *acpSession) commandPrompt(text string) (string, string, error) {
	name, args, slash := command.ParseCommand(text)
	if !slash {
		return text, "", nil
	}
	c, ok := s.commands.LookupPromptCommand(name)
	if !ok {
		return "", "", fmt.Errorf("unsupported ACP command /%s", name)
	}
	body := c.Instructions()
	if body == "" {
		return "", "", fmt.Errorf("command /%s has no instructions", name)
	}
	body = command.ExpandTemplate(body, args)
	return "<command-name>" + c.FullName() + "</command-name>\n\n" + command.WrapInvocation(c.FullName(), body) + "\n\n" + text, s.runtimeBuildParams.Plugins.RootForPath(c.FilePath), nil
}

func acpCommandCatalog(catalog []command.Info) []protocol.AvailableCommand {
	commands := make([]protocol.AvailableCommand, 0, len(catalog))
	for _, c := range catalog {
		commands = append(commands, protocol.AvailableCommand{Name: c.Name, Description: c.Description})
	}
	return commands
}

func (s *acpSession) sendCommands(turn *acp.Turn) error {
	catalog := s.commands.CustomCommands()
	if s.lastSentCommands != nil && slices.Equal(s.lastSentCommands, catalog) {
		return nil
	}
	if err := turn.SendUpdate(protocol.SessionNotification{Update: protocol.SessionUpdate{Value: protocol.SessionUpdateAvailableCommandsUpdateVariant{SessionUpdate: "available_commands_update", AvailableCommands: acpCommandCatalog(catalog)}}}); err != nil {
		return err
	}
	s.lastSentCommands = catalog
	return nil
}
