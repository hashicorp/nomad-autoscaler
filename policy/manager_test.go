// Copyright IBM Corp. 2020, 2026
// SPDX-License-Identifier: MPL-2.0

package policy

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/nomad-autoscaler/plugins/apm"
	"github.com/hashicorp/nomad-autoscaler/plugins/strategy"
	targetpkg "github.com/hashicorp/nomad-autoscaler/plugins/target"
	"github.com/hashicorp/nomad-autoscaler/sdk"
	"github.com/shoenig/test/must"
)

var errRetryable = errors.New("connection refused")

// MockDependencyGetter is a mock implementation of dependencyGetter for testing.
type MockDependencyGetter struct {
	APMLooker      apm.Looker
	APMLookerErr   error
	StrategyRunner strategy.Runner
	StrategyErr    error
}

func (m *MockDependencyGetter) GetAPMLooker(source string) (apm.Looker, error) {
	return m.APMLooker, m.APMLookerErr
}

func (m *MockDependencyGetter) GetStrategyRunner(name string) (strategy.Runner, error) {
	return m.StrategyRunner, m.StrategyErr
}

// Target mocks
type mockTargetGetter struct {
	count int
	msg   *mockTargetController
	err   error
}

func (mtrg *mockTargetGetter) GetTargetController(target *sdk.ScalingPolicyTarget) (targetpkg.Controller, error) {
	mtrg.count++

	return mtrg.msg, mtrg.err
}

type mockTargetController struct {
	scaleErr     error
	scaleLock    sync.Mutex
	scaleCalled  bool
	scaleDelay   time.Duration
	lastAction   sdk.ScalingAction
	statusLock   sync.Mutex
	statusCalled bool
	status       *sdk.TargetStatus
	statusErr    error
}

func (msg *mockTargetController) getScaleCalled() bool {
	msg.scaleLock.Lock()
	defer msg.scaleLock.Unlock()

	return msg.scaleCalled
}

func (msg *mockTargetController) getStatusCalled() bool {
	msg.statusLock.Lock()
	defer msg.statusLock.Unlock()

	return msg.statusCalled
}

func (msg *mockTargetController) Status(config map[string]string) (*sdk.TargetStatus, error) {
	msg.statusLock.Lock()
	msg.statusCalled = true
	msg.statusLock.Unlock()

	return msg.status, msg.statusErr
}

func (msg *mockTargetController) Scale(action sdk.ScalingAction, config map[string]string) error {
	msg.scaleLock.Lock()
	msg.scaleCalled = true
	msg.lastAction = action
	msg.scaleLock.Unlock()

	time.Sleep(msg.scaleDelay) // Simulate some processing delay

	return msg.scaleErr
}

// Source mocks
type mockSource struct {
	countLock     sync.Locker
	callsCount    int
	name          SourceName
	latestVersion map[PolicyID]*sdk.ScalingPolicy
	err           error
}

func (ms *mockSource) resetCounter() {
	ms.countLock.Lock()
	defer ms.countLock.Unlock()

	ms.callsCount = 0
}

func (ms *mockSource) getCallsCounter() int {
	ms.countLock.Lock()
	defer ms.countLock.Unlock()

	return ms.callsCount
}

func (ms *mockSource) GetLatestVersion(ctx context.Context, pID PolicyID) (*sdk.ScalingPolicy, error) {
	ms.countLock.Lock()
	defer ms.countLock.Unlock()

	ms.callsCount++
	return ms.latestVersion[pID], ms.err
}

func (ms *mockSource) Name() SourceName {
	return ms.name
}

func (ms *mockSource) MonitorIDs(ctx context.Context, monitorIDsReq MonitorIDsReq) {}
func (ms *mockSource) ReloadIDsMonitor()                                           {}

var policy1 = &sdk.ScalingPolicy{
	ID:      "policy1",
	Type:    sdk.ScalingPolicyTypeCluster,
	Enabled: true,
	Checks: []*sdk.ScalingPolicyCheck{
		{
			Name: "check1",
			Strategy: &sdk.ScalingPolicyStrategy{
				Name: "strategy",
			},
		},
		{
			Name: "check2",
			Strategy: &sdk.ScalingPolicyStrategy{
				Name: "strategy",
			},
		},
	},
	Target: &sdk.ScalingPolicyTarget{
		Name:   "testTarget",
		Config: map[string]string{},
	},

	EvaluationInterval: 5 * time.Minute,
}

var policy2 = &sdk.ScalingPolicy{
	ID:      "policy2",
	Enabled: true,
	Type:    sdk.ScalingPolicyTypeHorizontal,
	Checks: []*sdk.ScalingPolicyCheck{
		{
			Name: "check1",
			Strategy: &sdk.ScalingPolicyStrategy{
				Name: "strategy",
			},
		},
	},
	Target: &sdk.ScalingPolicyTarget{
		Name:   "testTarget",
		Config: map[string]string{},
	},
	EvaluationInterval: 5 * time.Minute,
}

var policy3 = &sdk.ScalingPolicy{
	ID:      "policy3",
	Type:    sdk.ScalingPolicyTypeHorizontal,
	Enabled: true,
	Checks: []*sdk.ScalingPolicyCheck{
		{
			Name: "check1",
			Strategy: &sdk.ScalingPolicyStrategy{
				Name: "strategy",
			},
		},
		{
			Name: "check2",
			Strategy: &sdk.ScalingPolicyStrategy{
				Name: "strategy",
			},
		},
	},
	Target: &sdk.ScalingPolicyTarget{
		Name:   "testTarget",
		Config: map[string]string{},
	},

	EvaluationInterval: 5 * time.Minute,
}

var mStatusController = &mockTargetController{
	status: &sdk.TargetStatus{
		Ready: true,
		Count: 1,
		Meta:  map[string]string{},
	},
}

func TestMonitoring(t *testing.T) {
	testCases := []struct {
		name                       string
		inputIDMessage             IDMessage
		initialHandlers            map[SourceName]map[PolicyID]*handlerTracker
		expCallsToLatestVersionMS1 int
		expCallsToLatestVersionMS2 int
	}{
		{
			name: "add_first_policy",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: true,
				},
				Source: "mock-source",
			},
			initialHandlers:            map[SourceName]map[PolicyID]*handlerTracker{},
			expCallsToLatestVersionMS1: 1,
		},
		{
			name: "add_new_policy",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: false,
					policy2.ID: true,
				},
				Source: "mock-source",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
			expCallsToLatestVersionMS1: 1,
		},
		{
			name: "add_new_policy_from_new_source",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy3.ID: true,
				},
				Source: "mock-source-2",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source-1": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
			expCallsToLatestVersionMS2: 1,
		},

		{
			name: "update_older_policy",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: false,
					policy2.ID: true,
				},
				Source: "mock-source",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
					policy2.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
				"mock-source-2": {
					policy3.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
			expCallsToLatestVersionMS1: 1,
		},
		{
			name: "no_updates",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: false,
					policy2.ID: false,
				},
				Source: "mock-source",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
					policy2.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
				"mock-source-2": {
					policy3.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
		},
		{
			name: "recreate_missing_handler_for_unchanged_policy",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: false,
				},
				Source: "mock-source",
			},
			initialHandlers:            map[SourceName]map[PolicyID]*handlerTracker{},
			expCallsToLatestVersionMS1: 1,
		},
		{
			name: "remove_policy",
			inputIDMessage: IDMessage{
				IDs: map[PolicyID]bool{
					policy1.ID: false,
				},
				Source: "mock-source",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
				"mock-source-2": {
					policy3.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
		},
		{
			name: "remove_all_policies",
			inputIDMessage: IDMessage{
				IDs:    map[PolicyID]bool{},
				Source: "mock-source",
			},
			initialHandlers: map[SourceName]map[PolicyID]*handlerTracker{
				"mock-source": {
					policy1.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
					policy2.ID: {
						updates: make(chan *sdk.ScalingPolicy, 1),
						cancel:  func() {},
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ms1 := &mockSource{
				countLock: &sync.Mutex{},
				name:      "mock-source",
				latestVersion: map[PolicyID]*sdk.ScalingPolicy{
					policy1.ID: policy1,
					policy2.ID: policy2,
				},
			}

			ms2 := &mockSource{
				countLock: &sync.Mutex{},
				name:      "mock-source-2",
				latestVersion: map[PolicyID]*sdk.ScalingPolicy{
					policy3.ID: policy3,
				},
			}

			testedManager := &Manager{
				policyIDsCh:    make(chan IDMessage, 1),
				policyIDsErrCh: make(chan error, 1),
				handlers:       tc.initialHandlers,
				log:            hclog.NewNullLogger(),
				handlersLock:   sync.RWMutex{},
				policySources: map[SourceName]Source{
					"mock-source":   ms1,
					"mock-source-2": ms2,
				},
				targetGetter: &mockTargetGetter{
					msg: mStatusController,
				},
				pluginManager: &MockDependencyGetter{},
			}

			ctx := context.Background()
			ms1.resetCounter()
			ms2.resetCounter()

			go func() {
				testedManager.monitorPolicies(ctx)
			}()

			testedManager.policyIDsCh <- tc.inputIDMessage

			// Give the manager time to process the message
			time.Sleep(time.Second)

			must.Eq(t, tc.expCallsToLatestVersionMS1, ms1.getCallsCounter())
			must.Eq(t, tc.expCallsToLatestVersionMS2, ms2.getCallsCounter())
			must.Eq(t, len(tc.inputIDMessage.IDs), testedManager.getHandlersNumPerSource(tc.inputIDMessage.Source))

			for id := range tc.inputIDMessage.IDs {
				ph, ok := testedManager.handlers[tc.inputIDMessage.Source][id]

				must.True(t, ok)
				must.NotNil(t, ph.cancel)
				must.NotNil(t, ph.updates)
			}
		})
	}
}

func TestProcessMessageAndUpdateHandlers_SourceError(t *testing.T) {
	testCases := []struct {
		name              string
		message           IDMessage
		sourceError       error
		expectedError     error
		expectedCallCount int
	}{
		{
			name: "recoverable source error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			sourceError:       errors.New("recoverable error"),
			expectedError:     nil,
			expectedCallCount: 3,
		},
		{
			name: "retryable source error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			sourceError:       errRetryable,
			expectedError:     nil,
			expectedCallCount: 3,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ms := &mockSource{
				name:          "mock-source",
				err:           tc.sourceError,
				latestVersion: map[PolicyID]*sdk.ScalingPolicy{},
				countLock:     &sync.Mutex{},
			}

			testedManager := &Manager{
				log:           hclog.NewNullLogger(),
				handlersLock:  sync.RWMutex{},
				policySources: map[SourceName]Source{"mock-source": ms},
			}

			ctx := context.Background()
			testedManager.processMessageAndUpdateHandlers(ctx, tc.message)
			must.Eq(t, tc.expectedCallCount, ms.callsCount)
		})
	}
}

func TestProcessMessageAndUpdateHandlers_GetTargetReporterError(t *testing.T) {
	testCases := []struct {
		name                string
		message             IDMessage
		targetReporterError error
		sourceError         error
		expectedError       error
		expectedCallCount   int
	}{
		{
			name: "recoverable_source_error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			sourceError:       errors.New("recoverable error"),
			expectedError:     nil,
			expectedCallCount: 3,
		},
		{
			name: "retryable_source_error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			targetReporterError: nil,
			sourceError:         errRetryable,
			expectedError:       nil,
			expectedCallCount:   3,
		},
		{
			name: "recoverable_target_error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			targetReporterError: errors.New("recoverable error"),
			expectedError:       nil,
			expectedCallCount:   3,
		},
		{
			name: "retryable_target_error",
			message: IDMessage{
				IDs: map[PolicyID]bool{
					"policy1": true,
					"policy2": true,
					"policy3": true,
				},
				Source: "mock-source"},
			targetReporterError: errRetryable,
			expectedError:       nil,
			expectedCallCount:   3,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ms := &mockSource{
				name: "mock-source",
				latestVersion: map[PolicyID]*sdk.ScalingPolicy{
					"policy1": {
						ID:   "policy1",
						Type: sdk.ScalingPolicyTypeCluster,
						Checks: []*sdk.ScalingPolicyCheck{
							{
								Name: "check1",
								Strategy: &sdk.ScalingPolicyStrategy{
									Name: "strategy",
								},
							},
						},
					},
					"policy2": {
						ID:   "policy2",
						Type: sdk.ScalingPolicyTypeHorizontal,
						Checks: []*sdk.ScalingPolicyCheck{
							{
								Name: "check1",
								Strategy: &sdk.ScalingPolicyStrategy{
									Name: "strategy",
								},
							},
						},
					},
					"policy3": {
						ID:   "policy3",
						Type: sdk.ScalingPolicyTypeVerticalCPU,
						Checks: []*sdk.ScalingPolicyCheck{
							{
								Name: "check1",
								Strategy: &sdk.ScalingPolicyStrategy{
									Name: "strategy",
								},
							},
						},
					},
				},
				countLock: &sync.Mutex{},
				err:       tc.sourceError,
			}

			// Create a mock target getter
			mStatusController := &mockTargetGetter{
				msg: &mockTargetController{},
				err: tc.targetReporterError,
			}

			testedManager := &Manager{
				log:           hclog.NewNullLogger(),
				handlersLock:  sync.RWMutex{},
				policySources: map[SourceName]Source{"mock-source": ms},
				targetGetter:  mStatusController,
			}

			ctx := context.Background()
			testedManager.processMessageAndUpdateHandlers(ctx, tc.message)
			must.Eq(t, tc.expectedCallCount, ms.callsCount)
		})
	}
}

func TestProcessMessageAndUpdateHandlers_RetriesTransientSourceError(t *testing.T) {
	t.Parallel()

	ms := &mockSource{
		name:          "mock-source",
		err:           errRetryable,
		latestVersion: map[PolicyID]*sdk.ScalingPolicy{},
		countLock:     &sync.Mutex{},
	}

	testedManager := &Manager{
		log:           hclog.NewNullLogger(),
		handlersLock:  sync.RWMutex{},
		handlers:      map[SourceName]map[PolicyID]*handlerTracker{},
		policySources: map[SourceName]Source{"mock-source": ms},
		policyIDsCh:   make(chan IDMessage, 1),
	}

	testedManager.processMessageAndUpdateHandlers(context.Background(), IDMessage{
		IDs:    map[PolicyID]bool{"policy1": true},
		Source: "mock-source",
	})

	select {
	case msg := <-testedManager.policyIDsCh:
		must.Eq(t, map[PolicyID]bool{"policy1": true}, msg.IDs)
		must.Eq(t, SourceName("mock-source"), msg.Source)
		must.True(t, msg.Partial)
	case <-time.After(DefaultRetryDelay + time.Second):
		t.Fatal("expected retry message for transient source error")
	}
}

func TestProcessMessageAndUpdateHandlers_RecreatesMissingHandlerForUnchangedPolicy(t *testing.T) {
	t.Parallel()

	ms := &mockSource{
		name: "mock-source",
		latestVersion: map[PolicyID]*sdk.ScalingPolicy{
			policy1.ID: policy1,
		},
		countLock: &sync.Mutex{},
	}

	testedManager := &Manager{
		log:          hclog.NewNullLogger(),
		handlersLock: sync.RWMutex{},
		handlers:     map[SourceName]map[PolicyID]*handlerTracker{},
		policySources: map[SourceName]Source{
			"mock-source": ms,
		},
		targetGetter: &mockTargetGetter{
			msg: mStatusController,
		},
		pluginManager: &MockDependencyGetter{},
	}

	ctx := context.Background()
	testedManager.processMessageAndUpdateHandlers(ctx, IDMessage{
		IDs: map[PolicyID]bool{
			policy1.ID: false,
		},
		Source: "mock-source",
	})

	must.Eq(t, 1, ms.getCallsCounter())
	must.Eq(t, 1, testedManager.getHandlersNumPerSource("mock-source"))
	must.NotNil(t, testedManager.handlers["mock-source"][policy1.ID])
}

// flakyTargetController returns a retryable error on the first Status call for
// the target whose "name" config value is failFor, and is healthy otherwise.
type flakyTargetController struct {
	mockTargetController
	failFor string

	failLock sync.Mutex
	failed   bool
}

func (f *flakyTargetController) Status(config map[string]string) (*sdk.TargetStatus, error) {
	f.failLock.Lock()
	defer f.failLock.Unlock()

	if config["name"] == f.failFor && !f.failed {
		f.failed = true
		return nil, errRetryable
	}
	return &sdk.TargetStatus{Ready: true, Count: 1, Meta: map[string]string{}}, nil
}

type flakyTargetGetter struct {
	controller targetpkg.Controller
}

func (f *flakyTargetGetter) GetTargetController(*sdk.ScalingPolicyTarget) (targetpkg.Controller, error) {
	return f.controller, nil
}

// newRetryTestManager returns a manager, and its source, with one valid policy
// per ID. The first attempt to start a handler for failFor fails with a
// retryable error.
func newRetryTestManager(failFor PolicyID, ids ...PolicyID) (*Manager, *mockSource) {
	ms := &mockSource{
		name:          "mock-source",
		countLock:     &sync.Mutex{},
		latestVersion: map[PolicyID]*sdk.ScalingPolicy{},
	}
	for _, id := range ids {
		ms.latestVersion[id] = &sdk.ScalingPolicy{
			ID:      id,
			Type:    sdk.ScalingPolicyTypeCluster,
			Enabled: true,
			Checks: []*sdk.ScalingPolicyCheck{{
				Name:     "check",
				Strategy: &sdk.ScalingPolicyStrategy{Name: "strategy"},
			}},
			Target: &sdk.ScalingPolicyTarget{
				Name:   "testTarget",
				Config: map[string]string{"name": id},
			},
			EvaluationInterval: 5 * time.Minute,
		}
	}

	return &Manager{
		log:            hclog.NewNullLogger(),
		handlers:       map[SourceName]map[PolicyID]*handlerTracker{},
		policySources:  map[SourceName]Source{ms.name: ms},
		policyIDsCh:    make(chan IDMessage, 2),
		policyIDsErrCh: make(chan error, 2),
		targetGetter: &flakyTargetGetter{
			controller: &flakyTargetController{failFor: failFor},
		},
		pluginManager: &MockDependencyGetter{},
	}, ms
}

// getHandlerTrackers returns a copy of the handler trackers of a source.
func getHandlerTrackers(m *Manager, source SourceName) map[PolicyID]*handlerTracker {
	m.handlersLock.RLock()
	defer m.handlersLock.RUnlock()

	return maps.Clone(m.handlers[source])
}

func TestMonitorPolicies_RetryKeepsOtherHandlers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, ms := newRetryTestManager("policy2", "policy1", "policy2", "policy3")
		go m.monitorPolicies(t.Context())

		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": true, "policy2": true, "policy3": true},
			Source: ms.name,
		}
		synctest.Wait()

		before := getHandlerTrackers(m, ms.name)
		must.MapContainsKeys(t, before, []PolicyID{"policy1", "policy3"})
		must.MapNotContainsKey(t, before, "policy2")

		time.Sleep(DefaultRetryDelay + time.Second)
		synctest.Wait()

		after := getHandlerTrackers(m, ms.name)
		must.MapLen(t, 3, after)
		must.NotNil(t, after["policy2"])

		// The other handlers must be the original ones, not new ones.
		must.True(t, before["policy1"] == after["policy1"])
		must.True(t, before["policy3"] == after["policy3"])
	})
}

func TestMonitorPolicies_FullListingStopsRemovedPolicy(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, ms := newRetryTestManager("", "policy1", "policy2", "policy3")
		go m.monitorPolicies(t.Context())

		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": true, "policy2": true, "policy3": true},
			Source: ms.name,
		}
		synctest.Wait()
		must.MapLen(t, 3, getHandlerTrackers(m, ms.name))

		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": false, "policy3": false},
			Source: ms.name,
		}
		synctest.Wait()

		handlers := getHandlerTrackers(m, ms.name)
		must.MapLen(t, 2, handlers)
		must.MapNotContainsKey(t, handlers, "policy2")
	})
}

func TestMonitorPolicies_RetryIgnoresRemovedPolicy(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, ms := newRetryTestManager("policy2", "policy1", "policy2", "policy3")
		go m.monitorPolicies(t.Context())

		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": true, "policy2": true, "policy3": true},
			Source: ms.name,
		}
		synctest.Wait()

		// policy2 is dropped from the listing while its retry is pending. The
		// source can still return it, as happens for disabled policies.
		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": false, "policy3": false},
			Source: ms.name,
		}
		time.Sleep(DefaultRetryDelay + time.Second)
		synctest.Wait()

		handlers := getHandlerTrackers(m, ms.name)
		must.MapLen(t, 2, handlers)
		must.MapNotContainsKey(t, handlers, "policy2")
	})
}

func TestMonitorPolicies_RetryDeliversUpdateToExistingHandler(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, ms := newRetryTestManager("", "policy1", "policy2")
		updates := make(chan *sdk.ScalingPolicy, 1)
		m.handlers[ms.name] = map[PolicyID]*handlerTracker{
			"policy1": {updates: make(chan *sdk.ScalingPolicy, 1), cancel: func() {}},
			"policy2": {updates: updates, cancel: func() {}},
		}
		ms.err = errRetryable
		go m.monitorPolicies(t.Context())

		// The source fails while fetching the new version of policy2.
		m.policyIDsCh <- IDMessage{
			IDs:    map[PolicyID]bool{"policy1": false, "policy2": true},
			Source: ms.name,
		}
		synctest.Wait()
		must.Eq(t, 0, len(updates))

		ms.countLock.Lock()
		ms.err = nil
		ms.countLock.Unlock()
		time.Sleep(DefaultRetryDelay + time.Second)
		synctest.Wait()

		must.Eq(t, 1, len(updates))
		must.Eq(t, "policy2", (<-updates).ID)
		must.MapLen(t, 2, getHandlerTrackers(m, ms.name))
	})
}
