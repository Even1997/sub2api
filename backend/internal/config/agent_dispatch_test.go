package config

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAgentDispatchEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name, mode, groups string
		want               []int64
		invalid            bool
	}{
		{"default", "", "", nil, false},
		{"observe", "observe", "2", []int64{2}, false},
		{"scoped", "enforce", "2,3,14", []int64{2, 3, 14}, false},
		{"mistyped", "protect", "3", nil, true},
		{"zero", "enforce", "0", nil, true},
		{"negative", "observe", "-2", nil, true},
		{"garbled", "enforce", "x", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetViperWithJWTSecret(t)
			t.Setenv("GATEWAY_OPENAI_AGENT_DISPATCH_MODE", tc.mode)
			t.Setenv("GATEWAY_OPENAI_AGENT_DISPATCH_GROUPS", tc.groups)
			c, err := Load()
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.mode == "" {
				require.Equal(t, "off", c.Gateway.OpenAIAgentDispatchMode)
				require.Empty(t, c.Gateway.OpenAIAgentDispatchGroups)
				return
			}
			require.Equal(t, tc.mode, c.Gateway.OpenAIAgentDispatchMode)
			require.Equal(t, tc.want, c.Gateway.OpenAIAgentDispatchGroups)
		})
	}
}
