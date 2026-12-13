package app

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
)

// buildCommands lists the palette's commands. Each hint is the key the
// command is bound to in the active keymap, so it stays right under the
// standard keymap and after a rebind.
func (m *Model) buildCommands() []command {
	const (
		secTabs = "Tabs"
		secOpen = "Open Tabs"
		secApp  = "Application"
	)
	km := m.keymap
	newTab := km.NewTab.Short()
	cmds := []command{
		{name: "New Tab: Blob Storage", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabBlob}}
		}},
		{name: "New Tab: Service Bus", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabServiceBus}}
		}},
		{name: "New Tab: Key Vault", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabKeyVault}}
		}},
		{name: "New Tab: App Configuration", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabAppConfig}}
		}},
		{name: "New Tab: Dashboard", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabDashboard}}
		}},
		{name: "New Tab: Azurite (local emulator)", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: openAzuriteTabMsg{}}
		}},
		{name: "New Tab: Blob (connection string)", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: openConnStringPromptMsg{}}
		}},
		{name: "Close Tab", hint: km.CloseTab.Short(), section: secTabs, action: func() commandAction {
			if len(m.tabs) <= 1 {
				return commandAction{quit: true}
			}
			return commandAction{msg: closeTabMsg{tabID: m.tabs[m.activeIdx].ID}}
		}},
		{name: "Next Tab", hint: km.NextTab.Short(), section: secTabs, action: func() commandAction {
			return commandAction{msg: nextTabMsg{}}
		}},
		{name: "Previous Tab", hint: km.PrevTab.Short(), section: secTabs, action: func() commandAction {
			return commandAction{msg: prevTabMsg{}}
		}},
	}

	// Jump to specific open tabs.
	for i, t := range m.tabs {
		label := fmt.Sprintf("Go to Tab %d: %s", i+1, t.contextLabel())
		hint := km.JumpBinding(i).Short()
		cmds = append(cmds, command{name: label, hint: hint, section: secOpen, action: func() commandAction {
			return commandAction{msg: jumpTabMsg{index: i}}
		}})
	}

	if m.updateOffered() {
		cmds = append(cmds, command{name: "Update lazyaz to " + m.updateLatest, section: secApp, action: func() commandAction {
			return commandAction{msg: startUpdateMsg{}}
		}})
	}
	if m.checkOffered() {
		cmds = append(cmds, command{name: "Check for updates", section: secApp, action: func() commandAction {
			return commandAction{msg: checkUpdatesMsg{}}
		}})
	}

	cmds = append(cmds,
		command{name: "Azure Login / Switch Tenant", section: secApp, action: func() commandAction {
			return commandAction{msg: openAzLoginMsg{}}
		}},
		command{name: "Refresh Azure Credentials", section: secApp, action: func() commandAction {
			return commandAction{msg: refreshCredentialsMsg{}}
		}},
		command{name: "Theme Picker", hint: km.ToggleThemePicker.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: openThemePickerMsg{}}
		}},
		command{name: "PIM: Activate role", hint: km.PIMOverlay.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: openPIMOverlayMsg{}}
		}},
		command{name: "Notifications History", hint: km.ToggleNotifications.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleNotificationsMsg{}}
		}},
		command{name: "Activity", hint: km.ToggleActivity.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleActivityMsg{}}
		}},
		command{name: "Help", hint: km.ToggleHelp.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleHelpMsg{}}
		}},
		command{name: "Quit", hint: km.Quit.Short(), section: secApp, action: func() commandAction {
			return commandAction{quit: true}
		}},
	)

	return cmds
}

func (m Model) handleCommandPalette(key string) (tea.Model, tea.Cmd) {
	cmd, executed, _ := m.cmdPalette.handleKey(key, m.keymap)
	if executed {
		action := cmd.action()
		if action.quit {
			return m, tea.Quit
		}
		if action.msg != nil {
			// Re-inject the message through Update.
			return m.Update(action.msg)
		}
		if action.cmd != nil {
			return m, action.cmd
		}
	}
	return m, nil
}
