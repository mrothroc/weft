package daemonproto

// ComponentDaemon is the stdio component every daemon-protocol method is
// registered under (plugin side) and routed to (host side, via
// ComponentRouter.RouteDaemon).
const ComponentDaemon = "daemon"
