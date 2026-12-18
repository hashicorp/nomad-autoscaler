// Copyright IBM Corp. 2020, 2025
// SPDX-License-Identifier: MPL-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute"
	"github.com/hashicorp/nomad/api"
	"github.com/stretchr/testify/assert"
)

func Test_azureNodeIDMap(t *testing.T) {
	testCases := []struct {
		inputNode           *api.Node
		expectedOutputID    string
		expectedOutputError error
		name                string
	}{
		{
			inputNode: &api.Node{
				Attributes: map[string]string{"unique.platform.azure.name": "13f56399-bd52-4150-9748-7190aae1ff21"},
			},
			expectedOutputID:    "13f56399-bd52-4150-9748-7190aae1ff21",
			expectedOutputError: nil,
			name:                "required attribute found",
		},
		{
			inputNode: &api.Node{
				Attributes: map[string]string{},
				Meta:       map[string]string{"unique.platform.azure.name": "13f56399-bd52-4150-9748-7190aae1ff21"},
			},
			expectedOutputID:    "13f56399-bd52-4150-9748-7190aae1ff21",
			expectedOutputError: nil,
			name:                "required fallback meta found",
		},
		{
			inputNode: &api.Node{
				Attributes: map[string]string{},
			},
			expectedOutputID:    "",
			expectedOutputError: errors.New(`attribute "unique.platform.azure.name" not found`),
			name:                "required attribute not found",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			actualID, actualErr := azureNodeIDMap(tc.inputNode)
			assert.Equal(t, tc.expectedOutputID, actualID, tc.name)
			assert.Equal(t, tc.expectedOutputError, actualErr, tc.name)
		})
	}
}

func Test_isFlexibleVMReady(t *testing.T) {
	testCases := []struct {
		name     string
		statuses []*armcompute.InstanceViewStatus
		expected bool
	}{
		{
			name: "both provisioned and running present",
			statuses: func() []*armcompute.InstanceViewStatus {
				a := "ProvisioningState/succeeded"
				b := "PowerState/running"
				return []*armcompute.InstanceViewStatus{
					{Code: &a},
					{Code: &b},
				}
			}(),
			expected: true,
		},
		{
			name:     "empty",
			statuses: []*armcompute.InstanceViewStatus{},
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			actual := isFlexibleVMReady(tc.statuses)
			assert.Equal(t, tc.expected, actual, tc.name)
		})
	}
}

// Flexible orchestration mode instance name: {scale-set-name}_{8-char-guid}
// Uniform orchestration mode instance name: {scale-set-name}_{instance-id}
func Test_idFromRemoteID(t *testing.T) {
	testCases := []struct {
		name           string
		mode           string
		remoteResource string
		vmScaleSet     string
		expectedID     string
		expectError    bool
	}{
		{
			name:           "uniform valid",
			mode:           orchestrationModeUniform,
			remoteResource: "myScaleSet_42",
			vmScaleSet:     "myScaleSet",
			expectedID:     "42",
			expectError:    false,
		},
		{
			name:           "flexible valid",
			mode:           orchestrationModeFlexible,
			remoteResource: "myFlexibleVM_abc123",
			vmScaleSet:     "myFlexibleVM",
			expectedID:     "myFlexibleVM_abc123",
			expectError:    false,
		},
		{
			name:           "uniform invalid name format",
			mode:           orchestrationModeUniform,
			remoteResource: "myScaleSet42",
			vmScaleSet:     "myScaleSet",
			expectedID:     "",
			expectError:    true,
		},
		{
			name:           "flexible invalid name format",
			mode:           orchestrationModeFlexible,
			remoteResource: "myFlexibleVMabc123",
			vmScaleSet:     "incorrectscaleset",
			expectedID:     "",
			expectError:    true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := idFromRemoteID(tc.mode, tc.remoteResource, tc.vmScaleSet)
			if tc.expectError {
				assert.Error(t, err, tc.name)
			} else {
				assert.NoError(t, err, tc.name)
				assert.Equal(t, tc.expectedID, got, tc.name)
			}
		})
	}
}

func TestSetupAzureClientCredentials(t *testing.T) {
	for _, key := range []string{"ARM_TENANT_ID", "ARM_CLIENT_ID", "ARM_SUBSCRIPTION_ID", "ARM_CLIENT_SECRET", "AZURE_CLIENT_ID"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		name      string
		config    map[string]string
		wantError bool
	}{
		{"system assigned identity", map[string]string{configKeySubscriptionID: "subscription"}, false},
		{"user assigned identity", map[string]string{configKeySubscriptionID: "subscription", configKeyClientID: "client"}, false},
		{"client secret", map[string]string{configKeySubscriptionID: "subscription", configKeyTenantID: "tenant", configKeyClientID: "client", configKeySecretKey: "secret"}, false},
		{"incomplete client secret", map[string]string{configKeySubscriptionID: "subscription", configKeySecretKey: "secret"}, true},
		{"missing subscription", map[string]string{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plugin TargetPlugin
			err := plugin.setupAzureClient(tc.config)
			if (err != nil) != tc.wantError {
				t.Fatalf("setupAzureClient() error = %v, wantError %v", err, tc.wantError)
			}
			if err == nil && (plugin.vm == nil || plugin.vmss == nil || plugin.vmssVMs == nil) {
				t.Fatal("Azure clients were not initialized")
			}
		})
	}
}

func TestAzureCredentialManagedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, clientID, environmentID, wantID string
	}{
		{"system assigned", "", "", ""},
		{"user assigned", "user-assigned-client", "", "user-assigned-client"},
		{"legacy environment", "", "legacy-client", "legacy-client"},
		{"configured client takes precedence", "configured-client", "legacy-client", "configured-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.URL.Query().Get("client_id")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"access_token":"test-token","expires_on":"%d","token_type":"Bearer"}`, time.Now().Add(time.Hour).Unix())
			}))
			defer server.Close()
			t.Setenv("IDENTITY_ENDPOINT", server.URL)
			t.Setenv("IDENTITY_HEADER", "test-header")
			t.Setenv("IDENTITY_SERVER_THUMBPRINT", "")
			t.Setenv("IMDS_ENDPOINT", "")
			t.Setenv("AZURE_CLIENT_ID", tc.environmentID)
			cred, err := azureCredential("", tc.clientID, "")
			if err != nil {
				t.Fatal(err)
			}
			token, err := cred.GetToken(context.Background(), policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
			if err != nil || token.Token != "test-token" {
				t.Fatalf("managed identity token = %q, error = %v", token.Token, err)
			}
			if got := <-requests; got != tc.wantID {
				t.Errorf("managed identity client ID = %q, want %q", got, tc.wantID)
			}
		})
	}
}

func TestAzureCredentialClientSecret(t *testing.T) {
	cred, err := azureCredential("tenant", "client", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cred.(*azidentity.ClientSecretCredential); !ok {
		t.Fatalf("credential = %T, want client-secret credential", cred)
	}
}
