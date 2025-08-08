package main

import (
	ocispec "github.com/opencontainers/runtime-spec/specs-go"
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	// Protobuf imports
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// Containerd typeurl package
	"github.com/containerd/typeurl"

	// Import robust containers response middleware
	"containerd-rest-proxy/container_middleware"

	// gRPC and gateway imports
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/credentials/insecure"

	// Import your generated protos (will be available after container build)
	"containerd-rest-proxy/protos/images"
	"containerd-rest-proxy/protos/containers"
	"containerd-rest-proxy/protos/tasks"
	"containerd-rest-proxy/protos/snapshots"

	// Import the runc v1 options package (will be available after container build)
	runcv1 "containerd-rest-proxy/protos/containerd/api/types/runc/options"
)


// These variables are used throughout the code for type URL resolution
var (
	specURL       string
	optionsURL    string
	optionsV2URL  string
	checkpointURL string
	checkpointV2URL string
	typeURLMappings map[string]string
)

// responseInterceptor captures HTTP responses for modification
type responseInterceptor struct {
	http.ResponseWriter
	body          *bytes.Buffer
	header        http.Header
	statusCode    int
}

// WriteHeader captures the status code
func (ri *responseInterceptor) WriteHeader(statusCode int) {
	ri.statusCode = statusCode
}

// Write captures the response body
func (ri *responseInterceptor) Write(b []byte) (int, error) {
	return ri.body.Write(b)
}

// Header captures and returns the response headers
func (ri *responseInterceptor) Header() http.Header {
	if ri.header == nil {
		// Copy headers from the underlying ResponseWriter if not already present
		ri.header = make(http.Header)
		for k, v := range ri.ResponseWriter.Header() {
			for _, vv := range v {
				ri.header.Add(k, vv)
			}
		}
	}
	return ri.header
}

// Custom error handler to handle protobuf Any type errors
func customErrorHandler(ctx context.Context, mux *runtime.ServeMux, marshaler runtime.Marshaler, w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("[DEBUG] Custom error handler called for error: %v", err)

	// Check for protobuf Any type resolution errors (both runc v1 and v2)
	if strings.Contains(err.Error(), "unable to resolve") {
		log.Printf("[DEBUG] Detected protobuf Any type resolution error: %v", err)

		// Check for specific containerd types
		hasRuncV1 := strings.Contains(err.Error(), "containerd.runc.v1.Options") || strings.Contains(err.Error(), "containerd.runc.v1.CheckpointOptions")
		hasRuncV2 := strings.Contains(err.Error(), "containerd.runc.v2.Options") || strings.Contains(err.Error(), "containerd.runc.v2.CheckpointOptions")
		hasOciSpec := strings.Contains(err.Error(), "opencontainers.runtime-spec.v1.Spec")

		if hasRuncV1 || hasRuncV2 || hasOciSpec {
			log.Printf("[DEBUG] Detected containerd-specific protobuf Any type resolution error - type not registered with protoregistry")

			// For containers endpoint, return a simplified response
			if strings.Contains(r.URL.Path, "/containers") {
				log.Println("[DEBUG] Returning simplified containers response due to unresolved protobuf Any types")

				// Include which runtime version was detected in the error message
				errorMsg := "Container specs contain unregistered protobuf types"
				if hasRuncV2 {
					errorMsg += " (runc v2 runtime using v1 option types)"
					log.Println("[DEBUG] Note: Containerd uses v2 runtime shim but still encodes options as v1 types")
				} else if hasRuncV1 {
					errorMsg += " (runc v1)"
				}
				errorMsg += " - using response middleware approach"

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"containers": [], "error": "` + errorMsg + `"}`))
				return
			}
		}
	}

	// Check if this is a protobuf Any type error with empty/malformed value
	if strings.Contains(err.Error(), "unable to unmarshal") && strings.Contains(err.Error(), "types.containerd.io") {
		log.Println("[DEBUG] Detected protobuf Any type error - likely empty Any.Value causing wire format issue")

		// Check for specific wire format errors indicating empty Any values
		if strings.Contains(err.Error(), "invalid wire-format data") || strings.Contains(err.Error(), "cannot parse") {
			log.Println("[DEBUG] Wire format error detected - container likely has null/empty spec")
		}

		// For containers endpoint, return a simplified response
		if strings.Contains(r.URL.Path, "/containers") {
			log.Println("[DEBUG] Returning simplified containers response due to empty Any.Value in spec")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"containers": [], "error": "Container spec is null/empty - Any.Value contains no data to unmarshal"}`))
			return
		}
	}

	// For other errors, use default error handling
	runtime.DefaultHTTPErrorHandler(ctx, mux, marshaler, w, r, err)
}

// setupTypeURLMappings prepares the type URL mappings for containerd compatibility
func setupTypeURLMappings() {
	log.Println("Setting up containerd type URL mappings")

	// Log the type URLs we'll be using
	log.Printf("Using type URLs: %s, %s, %s", specURL, optionsURL, checkpointURL)

	// Add more comprehensive type URL mappings for the middleware
	typeURLMappings = map[string]string{
		// Standard protobuf type URLs - v1
		"type.googleapis.com/opencontainers.runtime-spec.v1.Spec": specURL,
		"type.googleapis.com/containerd.runc.v1.Options": optionsURL,
		"type.googleapis.com/containerd.runc.v1.CheckpointOptions": checkpointURL,

		// Standard protobuf type URLs - v2
		"type.googleapis.com/containerd.runc.v2.Options": optionsV2URL,
		"type.googleapis.com/containerd.runc.v2.CheckpointOptions": checkpointV2URL,

		// Containerd specific type URLs - v1
		"types.containerd.io/opencontainers/runtime-spec/1/Spec": specURL,
		"types.containerd.io/containerd.runc.v1.Options": optionsURL,
		"types.containerd.io/containerd.runc.v1.CheckpointOptions": checkpointURL,

		// Containerd specific type URLs - v2
		"types.containerd.io/containerd.runc.v2.Options": optionsV2URL,
		"types.containerd.io/containerd.runc.v2.CheckpointOptions": checkpointV2URL,

		// Short format URLs directly from container CLI output
		"containerd.runc.v1.Options": optionsURL,
		"containerd.runc.v2.Options": optionsV2URL, // Use proper v2 URL
		"containerd.runc.v1.CheckpointOptions": checkpointURL,
		"containerd.runc.v2.CheckpointOptions": checkpointV2URL, // Use proper v2 URL
		"opencontainers.runtime-spec.v1.Spec": specURL,

		// Even shorter variations (including v2)
		"runc.v1.Options": optionsURL,
		"runc.v2.Options": optionsV2URL,
		"runc.Options": optionsURL, // Default to v1 for generic "runc.Options"
		"runtime-spec.v1.Spec": specURL,
		"oci.Spec": specURL,

		// Variations from protobuf reflection
		"type.googleapis.com/types.containerd.io.opencontainers.runtime_spec.v1.Spec": specURL,
		"type.googleapis.com/types.containerd.io.Spec": specURL,
	}

	log.Println("\u2705 Type URL mappings configured")
}

// Helper function to register with typeurl only (not protoregistry)
func registerWithTypeURL(msg interface{}, typeURL string) {
	typeurl.Register(msg, typeURL)
	log.Printf("Registered %T with typeurl as %s", msg, typeURL)
}

// Helper function to register with protoregistry safely
func registerWithProtoRegistry(msg proto.Message) {
	// Check if the type is already registered
	msgType := msg.ProtoReflect().Type()
	_, err := protoregistry.GlobalTypes.FindMessageByName(msgType.Descriptor().FullName())
	if err == nil {
		// Type is already registered
		log.Printf("Type %T is already registered with protoregistry.GlobalTypes, skipping", msg)
		return
	}

	// Register with protoregistry.GlobalTypes
	if err := protoregistry.GlobalTypes.RegisterMessage(msgType); err != nil {
		log.Printf("Warning: Failed to register %T with protoregistry: %v", msg, err)
	} else {
		log.Printf("Registered %T with protoregistry.GlobalTypes", msg)
	}
}

func init() {
	typeurl.Register(&ocispec.Spec{}, "types.containerd.io/opencontainers/runtime-spec/1/Spec") // Register OCI spec Go struct

	// Set global type URLs for response middleware (v1 and v2)
	// Note: Even though v2 runtime shim exists, the API still uses v1 option types
	specURL = "types.containerd.io/opencontainers/runtime-spec/1/Spec"
	optionsURL = "types.containerd.io/containerd.runc.v1.Options"
	optionsV2URL = "types.containerd.io/containerd.runc.v2.Options" // For mapping only, not actual type
	checkpointURL = "types.containerd.io/containerd.runc.v1.CheckpointOptions"
	checkpointV2URL = "types.containerd.io/containerd.runc.v2.CheckpointOptions" // For mapping only, not actual type

	log.Printf("Initialized type URLs for response middleware handling: %s, %s", specURL, optionsURL)
	log.Printf("Also mapping v2 type URLs to v1 types: %s, %s", optionsV2URL, checkpointV2URL)

	// Setup type URL mappings for consistent handling
	setupTypeURLMappings()

	// Register runc v1 types with typeurl using the exact type URLs containerd uses
	typeurl.Register(&runcv1.Options{}, optionsURL)
	typeurl.Register(&runcv1.CheckpointOptions{}, checkpointURL)
	log.Printf("Registered runc v1 types with typeurl: Options, CheckpointOptions")

	// Note: The runc v1 types are already registered with protoregistry.GlobalTypes
	// by the protoc-generated code, so we don't need to register them again.
	log.Printf("Using protoc-generated runc v1 types already registered with protoregistry.GlobalTypes")

	log.Printf("✅ Using response middleware for type handling - v2 runtime shim uses v1 option types")
}

func customHeaderMatcher(key string) (string, bool) {
	if key == "containerd-namespace" {
		return key, true
	}
	return runtime.DefaultHeaderMatcher(key)
}

func metadataAnnotator(ctx context.Context, req *http.Request) metadata.MD {
	namespace := req.Header.Get("containerd-namespace")
	if namespace != "" {
		log.Println("[DEBUG] Forwarding namespace:", namespace)
		return metadata.Pairs("containerd-namespace", namespace)
	}
	return metadata.MD{}
}

// typeFixingMiddleware is a middleware that fixes type URLs in the response
func typeFixingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip middleware for non-JSON responses
		if !strings.Contains(r.Header.Get("Accept"), "application/json") {
			next.ServeHTTP(w, r)
			return
		}

		// Create response interceptor
		ri := &responseInterceptor{
			ResponseWriter: w,
			body:          &bytes.Buffer{},
			statusCode:    http.StatusOK,
		}

		// Call the next handler with our interceptor
		next.ServeHTTP(ri, r)

		// Get the response body
		body := ri.body.Bytes()

		// Only process JSON responses
		contentType := ri.Header().Get("Content-Type")
		if !strings.Contains(contentType, "application/json") {
			// Pass through non-JSON responses
			for k, v := range ri.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(ri.statusCode)
			w.Write(body)
			return
		}

		// Check if the body is empty
		if len(body) == 0 {
			// Pass through empty responses
			for k, v := range ri.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(ri.statusCode)
			return
		}

		// Initialize modified flag
		modified := false
		bodyStr := string(body)

		// Map non-empty v2 Options to v1 Options (since v2 doesn't actually exist in API)
		if strings.Contains(bodyStr, `"@type":"types.containerd.io/containerd.runc.v2.Options"`) {
			log.Println("[DEBUG] 🔄 Mapping v2 Options to v1 Options type URL")
			bodyStr = strings.ReplaceAll(bodyStr,
				`"@type":"types.containerd.io/containerd.runc.v2.Options"`,
				`"@type":"types.containerd.io/containerd.runc.v1.Options"`)
			modified = true
		}

		// Check for empty runc v1 CheckpointOptions Any patterns
		if strings.Contains(bodyStr, `"@type":"types.containerd.io/containerd.runc.v1.CheckpointOptions"`) &&
		   strings.Contains(bodyStr, `"value":""`) {
			log.Println("[DEBUG] ⚠️ Found empty Any.Value for runc v1 CheckpointOptions - replacing with null")
			bodyStr = strings.ReplaceAll(bodyStr,
				`{"@type":"types.containerd.io/containerd.runc.v1.CheckpointOptions","value":""}`,
				`null`)
			modified = true
		}

		// Check for empty runc v2 CheckpointOptions Any patterns
		if strings.Contains(bodyStr, `"@type":"types.containerd.io/containerd.runc.v2.CheckpointOptions"`) &&
		   strings.Contains(bodyStr, `"value":""`) {
			log.Println("[DEBUG] ⚠️ Found empty Any.Value for runc v2 CheckpointOptions - replacing with null")
			bodyStr = strings.ReplaceAll(bodyStr,
				`{"@type":"types.containerd.io/containerd.runc.v2.CheckpointOptions","value":""}`,
				`null`)
			modified = true
		}

		// Map non-empty v2 CheckpointOptions to v1 CheckpointOptions (since v2 doesn't actually exist in API)
		if strings.Contains(bodyStr, `"@type":"types.containerd.io/containerd.runc.v2.CheckpointOptions"`) {
			log.Println("[DEBUG] 🔄 Mapping v2 CheckpointOptions to v1 CheckpointOptions type URL")
			bodyStr = strings.ReplaceAll(bodyStr,
				`"@type":"types.containerd.io/containerd.runc.v2.CheckpointOptions"`,
				`"@type":"types.containerd.io/containerd.runc.v1.CheckpointOptions"`)
			modified = true
		}

		// Use hardcoded type URLs since we removed the stub types

		// Fix OCI spec type URL - handle all possible variations
		if strings.Contains(bodyStr, "type.googleapis.com/types.containerd.io.opencontainers.runtime_spec.v1.Spec") {
			bodyStr = strings.ReplaceAll(bodyStr,
				"type.googleapis.com/types.containerd.io.opencontainers.runtime_spec.v1.Spec",
				"types.containerd.io/opencontainers/runtime-spec/1/Spec")
			modified = true
		} else if strings.Contains(bodyStr, "type.googleapis.com/types.containerd.io.Spec") {
			bodyStr = strings.ReplaceAll(bodyStr,
				"type.googleapis.com/types.containerd.io.Spec",
				"types.containerd.io/opencontainers/runtime-spec/1/Spec")
			modified = true
		}

		// Fix runc Options type URL
		if strings.Contains(bodyStr, "type.googleapis.com/containerd.runc.v1.Options") {
			bodyStr = strings.ReplaceAll(bodyStr,
				"type.googleapis.com/containerd.runc.v1.Options",
				"types.containerd.io/containerd.runc.v1.Options")
			modified = true
		}

		// Fix runc CheckpointOptions type URL
		if strings.Contains(bodyStr, "type.googleapis.com/containerd.runc.v1.CheckpointOptions") {
			bodyStr = strings.ReplaceAll(bodyStr,
				"type.googleapis.com/containerd.runc.v1.CheckpointOptions",
				"types.containerd.io/containerd.runc.v1.CheckpointOptions")
			modified = true
		}

		// If we modified the body, write the new body with the original headers and status code
		if modified {
			log.Println("Modified response body to fix type URLs")

			// Write the headers
			for k, v := range ri.Header() {
				w.Header()[k] = v
			}

			// Set the content length to the new body length
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bodyStr)))

			// Write the status code
			w.WriteHeader(ri.statusCode)

			// Write the modified body
			if _, err := w.Write([]byte(bodyStr)); err != nil {
				log.Printf("Error writing response body: %v", err)
			}
		} else {
			// No modifications needed, write the original response
			log.Println("No type URL modifications needed")

			// Write the headers
			for k, v := range ri.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(ri.statusCode)
			// Write the original body
			if _, err := w.Write(ri.body.Bytes()); err != nil {
				log.Printf("Error writing response body: %v", err)
			}
		}
	})
}

// Custom type resolver for protojson.UnmarshalOptions
type customTypeResolver struct{}

func (r *customTypeResolver) FindMessageByURL(url string) (protoreflect.MessageType, error) {
	// We can't directly implement this method with our current approach
	// Instead, we'll rely on protoregistry.GlobalTypes which is already populated
	// by the protoc-generated code
	return protoregistry.GlobalTypes.FindMessageByURL(url)
}

// Other resolver methods required by the interface
func (r *customTypeResolver) FindMessageByName(message protoreflect.FullName) (protoreflect.MessageType, error) {
	return protoregistry.GlobalTypes.FindMessageByName(message)
}

func (r *customTypeResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	return protoregistry.GlobalTypes.FindExtensionByName(field)
}

func (r *customTypeResolver) FindExtensionByNumber(message protoreflect.FullName, field protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	return protoregistry.GlobalTypes.FindExtensionByNumber(message, field)
}

func main() {
	ctx := context.Background()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Create custom type resolver for protobuf Any types
	resolver := &customTypeResolver{}

	// Use JSONPb marshaler with custom type resolver
	customMarshaler := &runtime.JSONPb{
		MarshalOptions: protojson.MarshalOptions{
			UseProtoNames:   true,
			EmitUnpopulated: false,
			Resolver:        resolver, // Critical for response marshaling
		},
		UnmarshalOptions: protojson.UnmarshalOptions{
			DiscardUnknown: true,
			Resolver:        resolver, // For request unmarshaling
		},
	}
	log.Printf("[DEBUG] Created marshaler with custom type resolver for containerd types")

	mux := runtime.NewServeMux(
		runtime.WithIncomingHeaderMatcher(customHeaderMatcher),
		runtime.WithMetadata(metadataAnnotator),
		runtime.WithMarshalerOption(runtime.MIMEWildcard, customMarshaler),
		runtime.WithErrorHandler(customErrorHandler),
	)

	// Connection options for containerd socket
	opts := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	connAddr := "unix:///run/containerd/containerd.sock"

	// Register gRPC-Gateway handlers (generated during container build)
	if err := images.RegisterImagesHandlerFromEndpoint(ctx, mux, connAddr, opts); err != nil {
		log.Fatalf("Failed to register images service: %v", err)
	}
	if err := containers.RegisterContainersHandlerFromEndpoint(ctx, mux, connAddr, opts); err != nil {
		log.Fatalf("Failed to register containers service: %v", err)
	}
	if err := tasks.RegisterTasksHandlerFromEndpoint(ctx, mux, connAddr, opts); err != nil {
		log.Fatalf("Failed to register tasks service: %v", err)
	}
	if err := snapshots.RegisterSnapshotsHandlerFromEndpoint(ctx, mux, connAddr, opts); err != nil {
		log.Fatalf("Failed to register snapshots service: %v", err)
	}
	
	log.Println("All gRPC-Gateway services registered successfully")

	// Add special logging for debugging container endpoints
	log.Println("[DEBUG] Container endpoint handling enhanced with type URL mappings")
	
	// Create a middleware chain for proper request/response handling
	// Order matters: container creation middleware first, then type fixing middleware
	// Compose the middleware chain:
	// containerCreationMiddleware -> ContainersResponseMiddleware -> typeFixingMiddleware -> mux
	handler := container_middleware.ContainerCreationMiddleware(
    container_middleware.ContainersResponseMiddleware(
        typeFixingMiddleware(mux),
    ),
)

	log.Println("✅ Container creation middleware enabled - will persist OCI specs to disk")
	log.Println("REST server listening on :8080")
	if err := http.ListenAndServe(":8080", handler); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
