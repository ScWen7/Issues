package runner

import (
	"context"
	"errors"

	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

type RoutingExecutor struct {
	Local              runtime.AgentExecutor
	Hub                *Hub
	PreferRemoteNoCode bool
}

func (e RoutingExecutor) Execute(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
	if req.RunnerID != "" {
		if e.Hub == nil {
			return runtime.ExecuteResult{}, errors.New("explicit runner requires a runner hub")
		}
		return e.Hub.ExecuteRemote(ctx, req.RunnerID, req)
	}
	if req.NoCodeAccess && e.Hub != nil && (e.Local == nil || e.PreferRemoteNoCode) {
		if id, ok := e.Hub.PickNoCodeRunner(req.PreferredMemberID, req.Model.Provider, req.SandboxKey); ok {
			return e.Hub.ExecuteRemote(ctx, id, req)
		}
	}
	if e.Local == nil {
		return runtime.ExecuteResult{}, ErrRunnerOffline
	}
	return e.Local.Execute(ctx, req)
}
