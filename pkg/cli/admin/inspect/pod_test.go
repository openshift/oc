package inspect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/cli-runtime/pkg/printers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// logResponse describes an httptest response for a pod log request.
// A zero value means HTTP 200 with a successful log body.
type logResponse struct {
	code    int
	reason  metav1.StatusReason
	message string
}

func TestGatherContainerLogsPreviousUnavailable(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-ns",
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "test-container"}},
		},
	}
	container := &pod.Spec.Containers[0]

	tests := []struct {
		name      string
		current   logResponse
		previous  logResponse
		wantErr   func(error) bool
		wantFiles map[string]string
	}{
		{
			name: "both current and previous logs succeed",
			wantFiles: map[string]string{
				"current.log":  "current log line\n",
				"previous.log": "previous log line\n",
			},
		},
		{
			name: "previous 400 for runtime-gone container is ignored",
			previous: logResponse{
				code:    http.StatusBadRequest,
				reason:  metav1.StatusReasonBadRequest,
				message: "unable to retrieve container logs for containerd://abcdef",
			},
			wantFiles: map[string]string{
				"current.log":  "current log line\n",
				"previous.log": "",
			},
		},
		{
			name: "previous 400 for never-restarted container is ignored",
			previous: logResponse{
				code:    http.StatusBadRequest,
				reason:  metav1.StatusReasonBadRequest,
				message: `previous terminated container "test-container" in pod "test-pod" not found`,
			},
			wantFiles: map[string]string{
				"current.log":  "current log line\n",
				"previous.log": "",
			},
		},
		{
			name: "previous 500 is still returned and triggers insecure retry",
			previous: logResponse{
				code:    http.StatusInternalServerError,
				reason:  metav1.StatusReasonInternalError,
				message: "failed to get previous container logs",
			},
			wantErr: apierrors.IsInternalError,
			wantFiles: map[string]string{
				"current.log":           "current log line\n",
				"previous.log":          "",
				"previous.insecure.log": "",
			},
		},
		{
			name: "current 400 still fails the run",
			current: logResponse{
				code:    http.StatusBadRequest,
				reason:  metav1.StatusReasonBadRequest,
				message: "unable to retrieve container logs for containerd://abcdef",
			},
			wantErr: apierrors.IsBadRequest,
			wantFiles: map[string]string{
				"current.log":          "",
				"current.insecure.log": "",
				"previous.log":         "previous log line\n",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("previous") == "true" {
					writeLogResponse(w, tt.previous, "previous log line\n")
					return
				}
				writeLogResponse(w, tt.current, "current log line\n")
			}))
			defer srv.Close()

			o := newTestInspectOptions(t, srv.URL)
			destDir := t.TempDir()

			err := o.gatherContainerLogs(context.Background(), destDir, pod, container)
			switch {
			case tt.wantErr == nil:
				if err != nil {
					t.Fatalf("expected nil error, got: %v", err)
				}
			case err == nil:
				t.Fatal("expected error, got nil")
			default:
				// utilerrors.Aggregate does not support errors.As, so visit members via FilterOut.
				if remaining := utilerrors.FilterOut(err, tt.wantErr); remaining != nil {
					t.Fatalf("expected matching error, got: %v", err)
				}
			}

			gotFiles, readErr := readDirFiles(destDir)
			if readErr != nil {
				t.Fatalf("failed to read destDir: %v", readErr)
			}
			if diff := cmp.Diff(tt.wantFiles, gotFiles); diff != "" {
				t.Fatalf("destDir files mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func newTestInspectOptions(t *testing.T, host string) *InspectOptions {
	t.Helper()
	kubeClient, err := kubernetes.NewForConfig(&rest.Config{Host: host})
	if err != nil {
		t.Fatalf("failed to create kube client: %v", err)
	}
	return &InspectOptions{
		kubeClient: kubeClient,
		fileWriter: NewMultiSourceWriter(&printers.YAMLPrinter{}),
	}
}

func writeLogResponse(w http.ResponseWriter, resp logResponse, successBody string) {
	if resp.code == 0 {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(successBody))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.code)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Status",
		},
		Status:  metav1.StatusFailure,
		Code:    int32(resp.code),
		Reason:  resp.reason,
		Message: resp.message,
	})
}

func readDirFiles(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = string(data)
	}
	return files, nil
}
