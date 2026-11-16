package tenantreconcile

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	maasv1alpha1 "github.com/opendatahub-io/models-as-a-service/maas-controller/api/maas/v1alpha1"

	. "github.com/onsi/gomega"
)

func TestCompileCapturePolicy(t *testing.T) {
	t.Run("nil logs produces the off-by-default, no-sampling-applied default", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(CompileCapturePolicy(nil)).To(Equal(CaptureDecision{CapturePrompt: false, CaptureCompletion: false, SampleRate: 100}))
	})

	t.Run("unset fields use their documented defaults", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(CompileCapturePolicy(&maasv1alpha1.TenantLogsConfig{})).To(Equal(CaptureDecision{CapturePrompt: false, CaptureCompletion: false, SampleRate: 100}))
	})

	t.Run("explicit values are honored", func(t *testing.T) {
		g := NewWithT(t)
		decision := CompileCapturePolicy(&maasv1alpha1.TenantLogsConfig{
			CapturePrompt:     ptr.To(true),
			CaptureCompletion: ptr.To(true),
			SampleRate:        ptr.To(int32(10)),
		})
		g.Expect(decision).To(Equal(CaptureDecision{CapturePrompt: true, CaptureCompletion: true, SampleRate: 10}))
	})
}

func TestRenderCapturePolicyLua(t *testing.T) {
	g := NewWithT(t)
	rendered := RenderCapturePolicyLua(CaptureDecision{CapturePrompt: false, CaptureCompletion: true, SampleRate: 50})
	g.Expect(rendered).To(Equal(`local POLICY = {prompt=false,completion=true,sample_rate=50}`))
}

func TestPatchUsageLogsCapturePolicy(t *testing.T) {
	efWithLuaFilter := func(inlineString string) *unstructured.Unstructured {
		return &unstructured.Unstructured{
			Object: map[string]any{
				"spec": map[string]any{
					"configPatches": []any{
						map[string]any{
							"applyTo": "HTTP_FILTER",
							"patch": map[string]any{
								"value": map[string]any{
									"name": usageLogsLuaFilterName,
									"typed_config": map[string]any{
										"default_source_code": map[string]any{
											"inline_string": inlineString,
										},
									},
								},
							},
						},
					},
				},
			},
		}
	}

	t.Run("replaces the placeholder with the rendered policy", func(t *testing.T) {
		g := NewWithT(t)
		ef := efWithLuaFilter("local MD_NS = \"x\"\n" + usageLogsCapturePolicyPlaceholder + "\nfunction envoy_on_request() end")

		decision := CompileCapturePolicy(&maasv1alpha1.TenantLogsConfig{CapturePrompt: ptr.To(true)})
		g.Expect(PatchUsageLogsCapturePolicy(ef, decision)).To(Succeed())

		configPatches, _, _ := unstructured.NestedSlice(ef.Object, "spec", "configPatches")
		patch := configPatches[0].(map[string]any)
		got, _, _ := unstructured.NestedString(patch, "patch", "value", "typed_config", "default_source_code", "inline_string")
		g.Expect(got).NotTo(ContainSubstring(usageLogsCapturePolicyPlaceholder))
		g.Expect(got).To(ContainSubstring(RenderCapturePolicyLua(decision)))
		g.Expect(got).To(ContainSubstring("function envoy_on_request() end"))
	})

	t.Run("errors when the placeholder is missing", func(t *testing.T) {
		g := NewWithT(t)
		ef := efWithLuaFilter("local MD_NS = \"x\"")
		err := PatchUsageLogsCapturePolicy(ef, CompileCapturePolicy(nil))
		g.Expect(err).To(MatchError(ContainSubstring("capture policy placeholder not found")))
	})

	t.Run("errors when the Lua filter patch is absent", func(t *testing.T) {
		g := NewWithT(t)
		ef := &unstructured.Unstructured{
			Object: map[string]any{"spec": map[string]any{"configPatches": []any{}}},
		}
		err := PatchUsageLogsCapturePolicy(ef, CompileCapturePolicy(nil))
		g.Expect(err).To(MatchError(ContainSubstring("no " + usageLogsLuaFilterName + " HTTP_FILTER patch found")))
	})

	t.Run("errors when configPatches is absent", func(t *testing.T) {
		g := NewWithT(t)
		ef := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		err := PatchUsageLogsCapturePolicy(ef, CompileCapturePolicy(nil))
		g.Expect(err).To(MatchError("configPatches not found"))
	})
}
