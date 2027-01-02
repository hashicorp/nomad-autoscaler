// Copyright IBM Corp. 2020, 2026
// SPDX-License-Identifier: MPL-2.0

package target

import (
	"context"
	"testing"
	"time"

	"github.com/hashicorp/nomad-autoscaler/plugins/shared"
	proto "github.com/hashicorp/nomad-autoscaler/plugins/target/proto/v1"
	"github.com/hashicorp/nomad-autoscaler/sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type scaleContextClient struct {
	proto.TargetPluginServiceClient
	calls       int
	hasDeadline bool
	remaining   time.Duration
	wait        bool
}

func (c *scaleContextClient) Scale(ctx context.Context, _ *proto.ScaleRequest, _ ...grpc.CallOption) (*proto.ScaleResponse, error) {
	c.calls++
	deadline, ok := ctx.Deadline()
	c.hasDeadline = ok
	if ok {
		c.remaining = time.Until(deadline)
	}
	if c.wait {
		// The fallback keeps the test from hanging if the timeout is missing.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
			return &proto.ScaleResponse{}, nil
		}
	}
	return &proto.ScaleResponse{}, nil
}

func TestPluginClientScaleTimeout(t *testing.T) {
	t.Run("configured timeout", func(t *testing.T) {
		client := &scaleContextClient{wait: true}
		p := &pluginClient{client: client, doneCTX: context.Background()}

		err := p.Scale(sdk.ScalingAction{}, map[string]string{shared.PluginConfigKeyGRPCTimeout: "20ms"})

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.True(t, client.hasDeadline)
		assert.LessOrEqual(t, client.remaining, 20*time.Millisecond)
	})

	t.Run("no timeout configured", func(t *testing.T) {
		client := &scaleContextClient{}
		p := &pluginClient{client: client, doneCTX: context.Background()}

		err := p.Scale(sdk.ScalingAction{}, nil)

		require.NoError(t, err)
		assert.Equal(t, 1, client.calls)
		assert.False(t, client.hasDeadline)
	})

	t.Run("invalid timeout", func(t *testing.T) {
		client := &scaleContextClient{}
		p := &pluginClient{client: client, doneCTX: context.Background()}

		err := p.Scale(sdk.ScalingAction{}, map[string]string{shared.PluginConfigKeyGRPCTimeout: "invalid"})

		require.Error(t, err)
		assert.Equal(t, 0, client.calls)
	})
}
