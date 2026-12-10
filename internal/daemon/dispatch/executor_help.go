package dispatch

// LocalExecutorSelectionHelp is shared by the MCP schema and CLI flag help.
const LocalExecutorSelectionHelp = "For local pool and ad hoc dispatch, an explicit executor wins; otherwise daemon.yaml default_executor selects a registered executor (refusing if unavailable), or, without a default, exactly one automatic inventory executor is selected and zero or several require an executor."
