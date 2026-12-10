// model-lease-proxy changes only a received lease's model values. It models an
// older/provider-invalid contract; it is not a remote provider implementation.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

var realBinary, omitModel, witness string

func main() {
	if err := proxy(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func proxy() error {
	child := exec.Command(realBinary, os.Args[1:]...) // #nosec G702 -- realBinary is linked in by the test that builds this proxy; the arguments are the host's plugin launch arguments.
	child.Stderr = os.Stderr
	input, err := child.StdinPipe()
	if err != nil {
		return err
	}
	output, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	if err = child.Start(); err != nil {
		return err
	}
	var leases sync.Map
	go func() {
		defer func() { _ = input.Close() }()
		reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(input)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				return
			}
			var request transport.Request
			if json.Unmarshal(raw, &request) == nil && request.Method == daemonproto.MethodWorkerLease {
				selected, err := daemonproto.DecodeWorkerLeaseParamsForRecovery(request.Params)
				if err != nil {
					return
				}
				leases.Store(request.RequestID, selected)
			}
			if writer.WriteFrame(json.RawMessage(raw)) != nil {
				return
			}
		}
	}()
	reader, writer := transport.NewReader(output), transport.NewWriter(os.Stdout)
	for {
		raw, err := reader.ReadFrame()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var response transport.Response
		if json.Unmarshal(raw, &response) == nil && response.Type == transport.TypeResponse {
			if selected, ok := leases.LoadAndDelete(response.RequestID); ok && response.Error == nil {
				lease, err := daemonproto.DecodeWorkerLeaseForRequest(response.Result, selected)
				if err != nil {
					return err
				}
				if lease.LeaseToken != "" {
					if omitModel == "true" {
						lease.Contract.Model = ""
						for name, recipe := range lease.Contract.ExecutorDefaults {
							recipe.Model = ""
							lease.Contract.ExecutorDefaults[name] = recipe
						}
						response.Result, err = json.Marshal(lease)
						if err != nil {
							return err
						}
						raw, err = json.Marshal(response)
						if err != nil {
							return err
						}
					}
					if err = os.WriteFile(witness, []byte("received staged lease; omitted="+omitModel), 0600); err != nil {
						return err
					}
				}
			}
		}
		if err = writer.WriteFrame(json.RawMessage(raw)); err != nil {
			return err
		}
	}
	return child.Wait()
}
