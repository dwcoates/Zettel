package sessionapi

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// SubagentUpdateNamesItsAgent reports whether act's producer restates the
// created agent on a spawn's running update: contract revision 4
// (SUBAGENT_UPDATE_NAMES_ITS_AGENT) and later. Below it the update upserted its
// start's row naming no agent, so such a row lacks it as expected old data.
func SubagentUpdateNamesItsAgent(act *conversationv1.AgentActivity) bool {
	return act.GetContract() >= conversationv1.AgentActivityContract_AGENT_ACTIVITY_CONTRACT_SUBAGENT_UPDATE_NAMES_ITS_AGENT
}

// SpawnCreatedAgent is the agent a spawn frame names as the one it created, nil
// when the frame names none. ONE PLACE: every consumer that learns a spawn's
// created agent from its frames reads it here, so an arm that comes to restate
// the agent is read by all of them at once.
//
// A START, A RUNNING UPDATE AND BOTH SETTLES each name it. The update does from
// contract revision 4 (SUBAGENT_UPDATE_NAMES_ITS_AGENT): it upserts its start's
// row, so a replay of a run still going serves the update and no start.
func SpawnCreatedAgent(spawn *conversationv1.AgentSubagent) *conversationv1.AgentId {
	switch frame := spawn.GetResult().(type) {
	case *conversationv1.AgentSubagent_Start:
		return frame.Start.GetCreatedAgentId()
	case *conversationv1.AgentSubagent_Update:
		return frame.Update.GetCreatedAgentId()
	case *conversationv1.AgentSubagent_Success:
		return frame.Success.GetCreatedAgentId()
	case *conversationv1.AgentSubagent_Failure:
		return frame.Failure.GetCreatedAgentId()
	}
	return nil
}

// PageAgent answers the agent the first row of a page that names one states:
// a prompt's recipient or a frame's own agent.
func PageAgent(page *conversationv1.HistoryPage) *conversationv1.AgentId {
	for _, entry := range page.GetEntries() {
		if agent := entry.GetEntry().GetUserPrompt().GetAgent(); agent.GetValue() != "" {
			return agent
		}
		if agent := entry.GetEntry().GetAgentFrame().GetAgentId(); agent.GetValue() != "" {
			return agent
		}
	}
	return nil
}
