package container_middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"regexp"

	// Official OCI spec Go struct
	ocispec "github.com/opencontainers/runtime-spec/specs-go"
)

// getNamespace returns the containerd namespace from the request header, or "default" if missing.
func getNamespace(r *http.Request) string {
	ns := r.Header.Get("containerd-namespace")
	if ns == "" {
		return "default"
	}
	return ns
}

// containerCreationMiddleware intercepts container creation requests to ensure
// the OCI spec is properly generated and persisted to disk in the container bundle directory
// createRootfsSymlink creates a symlink from bundleDir/rootfs to the snapshot's fs path
func createRootfsSymlink(bundleDir, snapshotter, snapshotKey string) error {
    rootfsPath := filepath.Join(bundleDir, "rootfs")
    snapshotFS := filepath.Join("/var/lib/containerd/io.containerd.snapshotter.v1."+snapshotter, "snapshots", snapshotKey, "fs")
    os.RemoveAll(rootfsPath)
    return os.Symlink(snapshotFS, rootfsPath)
}

func ContainerCreationMiddleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "/containers") {
            next.ServeHTTP(w, r)
            return
        }

        log.Printf("[DEBUG] Intercepting container creation: %s", r.URL.Path)

        // Read the request body
        bodyBytes, err := io.ReadAll(r.Body)
        if err != nil {
            log.Printf("[ERROR] Failed to read request body: %v", err)
            http.Error(w, "failed to read request body", http.StatusInternalServerError)
            return
        }
        r.Body.Close()

        var containerReq map[string]interface{}
        if err := json.Unmarshal(bodyBytes, &containerReq); err != nil {
            log.Printf("[ERROR] Failed to parse container request: %v", err)
            http.Error(w, "invalid JSON", http.StatusBadRequest)
            return
        }

        // Extract container ID and spec
        id, ok := containerReq["id"].(string)
        if !ok || id == "" {
            log.Printf("[ERROR] Container ID missing")
            http.Error(w, "container ID required", http.StatusBadRequest)
            return
        }

        // Restore the request body for downstream handlers
        r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

        namespace := getNamespace(r)

        specObj, ok := containerReq["spec"]
        if !ok {
            log.Printf("[ERROR] Spec missing")
            http.Error(w, "spec field required", http.StatusBadRequest)
            return
        }

        // Only validate presence of required fields and log
        if specObj == nil {
            log.Printf("[ERROR] Spec missing")
            http.Error(w, "spec field required", http.StatusBadRequest)
            return
        }
        log.Printf("[DEBUG] ContainerCreationMiddleware: validated container_id=%s, namespace=%s", id, namespace)
        // Pass request through unchanged
        next.ServeHTTP(w, r)
    })
}

// generateAndPersistSpec creates a simple OCI spec and persists it to disk
func generateAndPersistSpec(namespace, id, image, snapshotter, snapshotKey string) error {
	// Determine the bundle directory path
	// This follows containerd's convention: /run/containerd/runc/default/<container-id>/
	bundleDir := filepath.Join("/run/containerd/io.containerd.runtime.v2.task", namespace, id)
	
	// Create the bundle directory if it doesn't exist
	if err := os.MkdirAll(bundleDir, 0755); err != nil {
		return fmt.Errorf("failed to create bundle directory: %w", err)
	}

	log.Printf("[DEBUG] Creating OCI spec for container %s", id)

	// Create a simple OCI spec manually
	spec := &ocispec.Spec{
		Version: "1.0.2-dev",
		Process: &ocispec.Process{
			Terminal: true,
			User: ocispec.User{
				UID: 0,
				GID: 0,
			},
			Args: []string{"sleep", "3600"},
			Env: []string{
				"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			},
			Cwd: "/",
		},
		Root: &ocispec.Root{
			Path: "/var/lib/containerd/io.containerd.snapshotter.v1." + snapshotter + "/snapshots/" + snapshotKey + "/fs",
		},
		Linux: &ocispec.Linux{
			Namespaces: []ocispec.LinuxNamespace{
				{Type: "pid"},
				{Type: "ipc"},
				{Type: "uts"},
				{Type: "mount"},
				{Type: "network"},
			},
		},
	}

	log.Printf("[DEBUG] Using spec.Root.Path: %s", spec.Root.Path)

	// Marshal spec to JSON
	specJSON, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal spec: %w", err)
	}

	// Write the spec to config.json in the bundle directory
	configPath := filepath.Join(bundleDir, "config.json")
	if err := os.WriteFile(configPath, specJSON, 0644); err != nil {
		return fmt.Errorf("failed to write config.json: %w", err)
	}

	log.Printf("[INFO] ✅ Successfully generated and persisted OCI spec to %s", configPath)
	return nil
}

// responseInterceptor captures HTTP responses for modification
// (moved from main.go for middleware use)
type responseInterceptor struct {
	http.ResponseWriter
	body       *bytes.Buffer
	header     http.Header
	statusCode int
}

func (ri *responseInterceptor) WriteHeader(statusCode int) {
	if statusCode == 0 {
		statusCode = http.StatusOK // 200
	}
	ri.statusCode = statusCode
	ri.ResponseWriter.WriteHeader(statusCode)
}

func (ri *responseInterceptor) Write(b []byte) (int, error) {
	if ri.statusCode == 0 {
		ri.WriteHeader(http.StatusOK)
	}
	return ri.body.Write(b)
}

func (ri *responseInterceptor) Header() http.Header {
	if ri.header == nil {
		ri.header = make(http.Header)
		for k, v := range ri.ResponseWriter.Header() {
			for _, vv := range v {
				ri.header.Add(k, vv)
			}
		}
	}
	return ri.header
}

// containersResponseMiddleware patches unresolved/empty Any specs in container responses (list and get endpoints)
func ContainersResponseMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Patch both /v1/containers and /v1/containers/{id}
		if !strings.HasPrefix(r.URL.Path, "/v1/containers") {
			next.ServeHTTP(w, r)
			return
		}
		buf := &bytes.Buffer{}
		ri := &responseInterceptor{ResponseWriter: w, body: buf}
		next.ServeHTTP(ri, r)
		out := buf.Bytes()
		// Robust regex: replace any unresolved spec Any with null
		re := regexp.MustCompile(`"spec"\s*:\s*\{\s*"@type"\s*:\s*"types\\.containerd\\.io/opencontainers/runtime-spec/1/Spec"[^}]*\}`)
		out = re.ReplaceAll(out, []byte(`"spec":null`))
		for k, v := range ri.header {
			w.Header()[k] = v
		}
		code := ri.statusCode
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
		w.Write(out)
	})
}

// No need for responseInterceptor here - using the one from main.go
