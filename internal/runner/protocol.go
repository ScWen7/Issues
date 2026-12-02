// Package runner connects member-hosted executors and workspaces to the center.
package runner

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

const ProtocolVersion = "1"

type CallKind string

const (
	CallExecute          CallKind = "execute"
	CallCancel           CallKind = "cancel"
	CallWSSnapshot       CallKind = "ws.snapshot"
	CallWSCommonDir      CallKind = "ws.commonDir"
	CallWSEnsureWorktree CallKind = "ws.ensureWorktree"
	CallWSTreeDiff       CallKind = "ws.treeDiff"
	CallWSCheck          CallKind = "ws.check"
	CallWSRunDiff        CallKind = "ws.runDiff"
	CallWSOpen           CallKind = "ws.open"
	CallProbeProviders   CallKind = "runtime.probe"
)

func (k CallKind) invocable() bool {
	switch k {
	case CallExecute, CallWSSnapshot, CallWSCommonDir, CallWSEnsureWorktree, CallWSTreeDiff, CallWSCheck, CallWSRunDiff, CallWSOpen, CallProbeProviders:
		return true
	}
	return false
}

var (
	ErrRunnerOffline   = errors.New("runner offline")
	ErrRunnerLost      = errors.New("runner lease lost")
	ErrCallReplaced    = errors.New("runner call is no longer active")
	ErrVersionMismatch = errors.New("runner protocol version mismatch: upgrade required")
)

type HelloRequest struct {
	RunnerID        string                   `json:"runnerId"`
	Version         string                   `json:"version"`
	Hostname        string                   `json:"hostname"`
	Providers       []string                 `json:"providers"`
	ProviderDetails []runtime.ProviderHealth `json:"providerDetails,omitempty"`
	Repos           map[string]string        `json:"repos"`
	ShareNoCode     bool                     `json:"shareNoCode"`
}

type HelloResponse struct {
	OK       bool   `json:"ok"`
	RunnerID string `json:"runnerId"`
	MemberID string `json:"memberId"`
	LeaseMS  int64  `json:"leaseMs,omitempty"`
}

type Call struct {
	ID       string          `json:"id"`
	Deadline time.Time       `json:"deadline,omitzero"`
	Kind     CallKind        `json:"kind"`
	Payload  json.RawMessage `json:"payload"`
}

type PollResponse struct {
	Calls []Call `json:"calls"`
}
type EventsRequest struct {
	Events []runtime.StreamEvent `json:"events"`
}
type ResultRequest struct {
	Payload  json.RawMessage `json:"payload,omitempty"`
	Error    string          `json:"error,omitempty"`
	Canceled bool            `json:"canceled,omitempty"`
}

type CheckSpec = checker.Spec

type RunnerSummary struct {
	RunnerID        string                   `json:"runnerId"`
	MemberID        string                   `json:"memberId"`
	Hostname        string                   `json:"hostname"`
	Providers       []string                 `json:"providers"`
	ProviderDetails []runtime.ProviderHealth `json:"providerDetails,omitempty"`
	Repos           map[string]string        `json:"repos"`
	ShareNoCode     bool                     `json:"shareNoCode"`
	Online          bool                     `json:"online"`
	LastSeen        time.Time                `json:"lastSeen"`
	ActiveCalls     int                      `json:"activeCalls"`
}

type cancelRequest struct {
	CallID string `json:"callId"`
}
