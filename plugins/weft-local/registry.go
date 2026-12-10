package weftlocal

func registerAllHandlers(p *Plugin) {
	p.registerPingHandlers()
	p.registerReleaseHealthHandler()
	p.registerProjectHandlers()
	p.registerUnassignedReportHandler()
	p.registerInterchangeHandlers()
	p.registerTaskHandlers()
	p.registerTaskDepHandlers()
	p.registerReleaseHandlers()
	p.registerReleaseDepHandlers()
	p.registerEpicHandlers()
	p.registerDesignHandlers()
	p.registerJourneyHandlers()
	p.registerDecisionHandlers()
	p.registerKnowledgeHandlers()
	p.registerDaemonHandlers()
	p.registerCodeHandlers()
	p.registerDocRegionsHandlers()
}
