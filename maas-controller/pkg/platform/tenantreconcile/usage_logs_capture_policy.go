package tenantreconcile

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	maasv1alpha1 "github.com/opendatahub-io/models-as-a-service/maas-controller/api/maas/v1alpha1"
)

// usageLogsDefaultSampleRate is the tenant-wide SampleRate used when
// TenantLogsConfig.SampleRate is unset: capture every request (no sampling).
const usageLogsDefaultSampleRate = int32(100)

// usageLogsLuaFilterName is the companion Lua HTTP_FILTER that evaluates the
// compiled capture policy per request and extracts prompt/completion text.
const usageLogsLuaFilterName = "envoy.filters.http.lua.sse_tokens"

// usageLogsCapturePolicyPlaceholder marks where PatchUsageLogsCapturePolicy
// injects the compiled policy table into the Lua filter's inline source. It
// must match the placeholder line in the base manifest exactly.
const usageLogsCapturePolicyPlaceholder = "local POLICY = nil -- MAAS_CAPTURE_POLICY_PLACEHOLDER"

// CaptureDecision is the tenant-wide, resolved (non-pointer) prompt/
// completion/sampling policy, read from TenantLogsConfig.
type CaptureDecision struct {
	CapturePrompt     bool
	CaptureCompletion bool
	SampleRate        int32 // 0-100
}

// CompileCapturePolicy resolves a TenantLogsConfig into a CaptureDecision:
// CapturePrompt/CaptureCompletion default to false and SampleRate to 100
// (no sampling) when unset.
func CompileCapturePolicy(logs *maasv1alpha1.TenantLogsConfig) CaptureDecision {
	d := CaptureDecision{SampleRate: usageLogsDefaultSampleRate}
	if logs == nil {
		return d
	}
	d.CapturePrompt = ptr.Deref(logs.CapturePrompt, false)
	d.CaptureCompletion = ptr.Deref(logs.CaptureCompletion, false)
	d.SampleRate = ptr.Deref(logs.SampleRate, usageLogsDefaultSampleRate)
	return d
}

func luaBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// RenderCapturePolicyLua renders d as a Lua table literal assignable to
// POLICY, matching the shape the base manifest's Lua filter expects (see
// envoy-otel-access-log.yaml).
func RenderCapturePolicyLua(d CaptureDecision) string {
	return fmt.Sprintf("local POLICY = {prompt=%s,completion=%s,sample_rate=%d}",
		luaBool(d.CapturePrompt), luaBool(d.CaptureCompletion), d.SampleRate)
}

// PatchUsageLogsCapturePolicy injects the compiled prompt/completion/sampling
// policy into the usage-logs Lua filter, replacing the placeholder POLICY
// declaration in the base manifest with the tenant's resolved policy. This
// is the only mechanism controlling request_prompt/request_completion
// capture — the manifest declares both as always-present log attributes
// (like request_id) and relies entirely on the Lua filter to populate them
// per request according to this policy.
func PatchUsageLogsCapturePolicy(ef *unstructured.Unstructured, decision CaptureDecision) error {
	configPatches, found, err := unstructured.NestedSlice(ef.Object, "spec", "configPatches")
	if err != nil {
		return fmt.Errorf("read configPatches: %w", err)
	}
	if !found {
		return errors.New("configPatches not found")
	}

	rendered := RenderCapturePolicyLua(decision)
	patched := false
	for i, p := range configPatches {
		patch, ok := p.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(patch, "patch", "value", "name")
		if name != usageLogsLuaFilterName {
			continue
		}
		src, srcFound, err := unstructured.NestedString(patch, "patch", "value", "typed_config", "default_source_code", "inline_string")
		if err != nil {
			return fmt.Errorf("read Lua inline_string: %w", err)
		}
		if !srcFound {
			return fmt.Errorf("Lua filter %s has no default_source_code.inline_string", usageLogsLuaFilterName)
		}
		if !strings.Contains(src, usageLogsCapturePolicyPlaceholder) {
			return fmt.Errorf("capture policy placeholder not found in Lua filter %s", usageLogsLuaFilterName)
		}
		src = strings.Replace(src, usageLogsCapturePolicyPlaceholder, rendered, 1)
		if err := unstructured.SetNestedField(patch, src,
			"patch", "value", "typed_config", "default_source_code", "inline_string"); err != nil {
			return fmt.Errorf("write Lua inline_string: %w", err)
		}
		configPatches[i] = patch
		patched = true
		break
	}
	if !patched {
		return fmt.Errorf("no %s HTTP_FILTER patch found in configPatches", usageLogsLuaFilterName)
	}

	return unstructured.SetNestedSlice(ef.Object, configPatches, "spec", "configPatches")
}
