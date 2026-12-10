package main

import "testing"

func hostWireKinds(t *testing.T, src string) map[string]int {
	t.Helper()
	dir := writeTempFile(t, "wire.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	counts := map[string]int{}
	for _, v := range got {
		if v.kind == "forbidden-host-composed-plugin-wire" {
			counts[v.name]++
		}
	}
	return counts
}

// A map composed with project_id and marshaled into a plugin-component Query
// call is the knowledge-style leak — it MUST fail.
func TestHostWire_ComponentRoutedMarshal_Fails(t *testing.T) {
	src := `package fixture

import "encoding/json"

type rp struct{}

func (rp) Query(params []byte) {}

func leak(r rp, projectID string) {
	params, _ := json.Marshal(map[string]any{
		"action":     "search",
		"project_id": projectID,
	})
	r.Query(params)
}
`
	if hostWireKinds(t, src)["project_id"] == 0 {
		t.Fatal("expected forbidden-host-composed-plugin-wire for project_id in a Query-routed map")
	}
}

// A planted args["project_id"] index-assignment in a function that also routes
// to a plugin component MUST fail.
func TestHostWire_IndexAssignRouted_Fails(t *testing.T) {
	src := `package fixture

type router struct{}

func (router) RouteComponent(component string, params []byte) {}

func leak(r router, projectID string) {
	args := map[string]any{"action": "enqueue"}
	args["project_id"] = projectID
	r.RouteComponent("storage", nil)
	_ = args
}
`
	if hostWireKinds(t, src)["project_id"] == 0 {
		t.Fatal("expected forbidden-host-composed-plugin-wire for a routed args[\"project_id\"] assignment")
	}
}

// An EntityRequest body carrying project_id is the plugin's owned entity schema
// the host proxies — it MUST NOT fire, even alongside a routing sink.
func TestHostWire_EntityRequestBody_DoesNotFire(t *testing.T) {
	src := `package fixture

type EntityRequest struct {
	Entity string
	Body   map[string]string
}

type router struct{}

func (router) RouteComponent(component string, params []byte) {}

func proxy(r router, projectID string) {
	req := EntityRequest{
		Entity: "workspace_assignments",
		Body: map[string]string{
			"workspace_name": "ws",
			"project_id":     projectID,
		},
	}
	r.RouteComponent("storage", nil)
	_ = req
}
`
	if n := hostWireKinds(t, src)["project_id"]; n != 0 {
		t.Fatalf("EntityRequest body project_id must be exempt, got %d violations", n)
	}
}

// A host-internal arg map with project_id that never routes to a plugin
// component (the DispatchTask -> Handle shape) MUST NOT fire.
func TestHostWire_HostInternalNoSink_DoesNotFire(t *testing.T) {
	src := `package fixture

type tool struct{}

func (tool) Handle(args map[string]any) {}

func dispatch(t tool, projectID string) {
	args := map[string]any{"action": "enqueue"}
	args["project_id"] = projectID
	t.Handle(args)
}
`
	if n := hostWireKinds(t, src)["project_id"]; n != 0 {
		t.Fatalf("host-internal arg map (no routing sink) must not fire, got %d violations", n)
	}
}

// task_id is core vocabulary and MUST NOT fire even when routed.
func TestHostWire_TaskID_DoesNotFire(t *testing.T) {
	src := `package fixture

import "encoding/json"

type rp struct{}

func (rp) Query(params []byte) {}

func hydrate(r rp, taskID string) {
	params, _ := json.Marshal(map[string]any{"task_id": taskID})
	r.Query(params)
}
`
	counts := hostWireKinds(t, src)
	if len(counts) != 0 {
		t.Fatalf("task_id must never fire, got %+v", counts)
	}
}
