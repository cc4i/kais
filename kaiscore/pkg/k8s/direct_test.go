package k8s_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

func TestDirectReaderWrapsK8sStatusErrorsToEngineSentinels(t *testing.T) {
	t.Parallel()

	gr := schema.GroupResource{Group: "apps", Resource: "deployments"}
	statusCases := []struct {
		name     string
		k8sErr   error
		sentinel error
	}{
		{"409 conflict", apierrors.NewConflict(gr, "checkout-api", errors.New("rv mismatch")), engine.ErrConflict},
		{"403 forbidden", apierrors.NewForbidden(gr, "checkout-api", errors.New("rbac denied")), engine.ErrForbidden},
		{"404 not found", apierrors.NewNotFound(gr, "checkout-api"), engine.ErrNotFound},
	}

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
	}

	for _, tc := range statusCases {
		t.Run("Get/"+tc.name, func(t *testing.T) {
			t.Parallel()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
			dyn.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.k8sErr
			})
			reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
			_, err := reader.Get(context.Background(), engine.GVRDeployments, "prod", "checkout-api")
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("Get err = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
		})

		t.Run("List/"+tc.name, func(t *testing.T) {
			t.Parallel()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
			dyn.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.k8sErr
			})
			reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
			_, err := reader.List(context.Background(), engine.GVRDeployments, engine.ListOptions{Namespace: "prod"})
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("List err = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
		})

		t.Run("CanI/"+tc.name, func(t *testing.T) {
			t.Parallel()
			typed := k8sfake.NewClientset()
			typed.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.k8sErr
			})
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
			reader := k8s.NewDirectReader(&fakeClusterHelper{typed: typed}, dyn, "prod-gke")
			_, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "checkout-api", "patch")
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("CanI err = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
		})

		t.Run("DryRunPatch/"+tc.name, func(t *testing.T) {
			t.Parallel()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
			dyn.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, &unstructured.Unstructured{
					Object: map[string]any{
						"apiVersion": "apps/v1",
						"kind":       "Deployment",
						"metadata":   map[string]any{"name": "checkout-api", "namespace": "prod", "resourceVersion": "42"},
						"spec":       map[string]any{"replicas": int64(2)},
					},
				}, nil
			})
			dyn.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.k8sErr
			})
			reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
			_, err := reader.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "checkout-api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("DryRunPatch err = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
		})

		t.Run("ApplyPatch/"+tc.name, func(t *testing.T) {
			t.Parallel()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
			dyn.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.k8sErr
			})
			reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
			_, err := reader.ApplyPatch(context.Background(), engine.GVRDeployments, "prod", "checkout-api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("ApplyPatch err = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
		})
	}
}

func TestDirectReaderDryRunAndApplyPatchRVCharacterization(t *testing.T) {
	t.Parallel()

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)

	var seenPatch []byte
	var patchCount int
	dyn.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":            "checkout-api",
					"namespace":       "prod",
					"resourceVersion": "42",
					"managedFields":   []any{map[string]any{"manager": "kubectl"}},
				},
				"spec": map[string]any{"replicas": int64(2)},
			},
		}, nil
	})
	dyn.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		patchCount++
		seenPatch = append([]byte(nil), pa.GetPatch()...)
		// Return updated object with bumped resourceVersion.
		return true, &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":            "checkout-api",
					"namespace":       "prod",
					"resourceVersion": "43",
				},
				"spec": map[string]any{"replicas": int64(4)},
			},
		}, nil
	})

	reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
	preview, err := reader.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "checkout-api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge)
	if err != nil {
		t.Fatalf("DryRunPatch: %v", err)
	}
	if !preview.DryRunPassed || preview.ResourceVersion != "42" {
		t.Fatalf("unexpected DryRunPatch preview: %+v", preview)
	}
	if strings.Contains(preview.PreApplyYAML, "managedFields") {
		t.Errorf("DryRunPatch should strip managedFields from PreApplyYAML")
	}
	if !strings.Contains(preview.UnifiedDiff, "-     replicas: 2") && !strings.Contains(preview.UnifiedDiff, "replicas: 2") {
		t.Errorf("expected diff to mention replicas: 2, got:\n%s", preview.UnifiedDiff)
	}

	doc, err := reader.ApplyPatch(context.Background(), engine.GVRDeployments, "prod", "checkout-api", []byte(`{"metadata":{"resourceVersion":"42"},"spec":{"replicas":4}}`), engine.PatchMerge)
	if err != nil {
		t.Fatalf("ApplyPatch: %v", err)
	}
	if doc.Version != "43" || !strings.Contains(string(seenPatch), `"resourceVersion":"42"`) || patchCount != 2 {
		t.Fatalf("ApplyPatch doc=%+v seenPatch=%s patchCount=%d", doc, string(seenPatch), patchCount)
	}
}

func TestRestHelperCheckAccessWrapsHTTPStatusSentinels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		code     int
		sentinel error
	}{
		{http.StatusForbidden, engine.ErrForbidden},
		{http.StatusNotFound, engine.ErrNotFound},
		{http.StatusConflict, engine.ErrConflict},
	}

	for _, tc := range cases {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
					w.WriteHeader(tc.code)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
			if err != nil {
				t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
			}
			defer reader.Close()

			_, err = reader.CanI(context.Background(), "prod", engine.GVRDeployments, "checkout-api", "patch")
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("CanI HTTP %d err = %v, want errors.Is(_, %v)", tc.code, err, tc.sentinel)
			}
		})
	}

	// Also exercise HTTP 200 (allowed true/false), HTTP 500 default error, and malformed JSON body.
	t.Run("200 allowed", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
		}))
		defer srv.Close()
		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()
		allowed, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "checkout-api", "patch")
		if err != nil || !allowed {
			t.Fatalf("CanI 200 = (%v, %v), want (true, nil)", allowed, err)
		}
	})

	t.Run("500 internal error", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()
		_, err = reader.CanI(context.Background(), "prod", engine.GVRDeployments, "checkout-api", "patch")
		if err == nil || errors.Is(err, engine.ErrForbidden) || errors.Is(err, engine.ErrNotFound) || errors.Is(err, engine.ErrConflict) {
			t.Fatalf("CanI 500 unexpected err = %v", err)
		}
	})

	t.Run("200 malformed json", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{not-json`))
		}))
		defer srv.Close()
		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()
		if _, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "checkout-api", "patch"); err == nil {
			t.Fatalf("expected decode error for malformed SSAR JSON")
		}
	})
}

func TestDirectReaderGetSuccessAndDryRunPreGetError(t *testing.T) {
	t.Parallel()

	// Nil dynamic client fails closed on Get, DryRunPatch, and ApplyPatch.
	nilReader := k8s.NewDirectReader(nil, nil, "prod-gke")
	if _, err := nilReader.Get(context.Background(), engine.GVRDeployments, "prod", "api"); err == nil {
		t.Errorf("Get on nil dynamic client should fail")
	}
	if _, err := nilReader.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "api", []byte(`{}`), engine.PatchMerge); err == nil {
		t.Errorf("DryRunPatch on nil dynamic client should fail")
	}
	if _, err := nilReader.ApplyPatch(context.Background(), engine.GVRDeployments, "prod", "api", []byte(`{}`), engine.PatchMerge); err == nil {
		t.Errorf("ApplyPatch on nil dynamic client should fail")
	}

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
	dyn.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		ga := action.(k8stesting.GetAction)
		if ga.GetName() == "missing" {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "deployments"}, "missing")
		}
		return true, &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata":   map[string]any{"name": "api", "namespace": "prod", "resourceVersion": "77"},
				"spec":       map[string]any{"replicas": int64(3)},
			},
		}, nil
	})
	reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
	doc, err := reader.Get(context.Background(), engine.GVRDeployments, "prod", "api")
	if err != nil || doc == nil || doc.Version != "77" {
		t.Fatalf("Get success = (%+v, %v), want RV 77", doc, err)
	}
	if _, err := reader.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "missing", []byte(`{"spec":{"replicas":1}}`), engine.PatchMerge); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("DryRunPatch pre-Get 404 err = %v, want ErrNotFound", err)
	}
}
