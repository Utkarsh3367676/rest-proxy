# First stage: build Go binary
FROM golang:1.23 AS builder

WORKDIR /app

# Install tools
RUN apt-get update && apt-get install -y protobuf-compiler curl unzip git && \
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.30.0 && \
    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.3.0 && \
    go install github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-grpc-gateway@v2.18.1

# Copy your code (includes pre-cloned googleapis)
COPY . .

# Ensure Go binaries are in PATH
ENV PATH=$PATH:/go/bin

# Generate .pb.go, .pb.grpc.go, and .pb.gw.go files for main protos
RUN for dir in protos/images protos/containers protos/tasks protos/snapshots; do \
    protoc -I. \
    -Iprotos \
    -Iprotos/github.com \
    -Iprotos/github.com/containerd/containerd/api/types \
    -Iprotos/googleapis \
    --go_out=. --go_opt=paths=source_relative \
    --go-grpc_out=. --go-grpc_opt=paths=source_relative \
    --grpc-gateway_out=. --grpc-gateway_opt=paths=source_relative \
    $dir/*.proto; \
    done

# Compile the runc v1 Options and CheckpointOptions from oci.proto
RUN protoc -I. \
    -Iprotos \
    -Iprotos/googleapis \
    --go_out=. --go_opt=paths=source_relative \
    --go-grpc_out=. --go-grpc_opt=paths=source_relative \
    protos/containerd/api/types/runc/options/oci.proto

# 🔧 Compile the OCI spec.proto file to resolve opencontainers.runtime.v1.Spec
# RUN protoc -I. \
#     -Iprotos \
#     -Iprotos/googleapis \
#     --go_out=. --go_opt=paths=source_relative \
#     --go-grpc_out=. --go-grpc_opt=paths=source_relative \
#     protos/types/containerd/io/opencontainers/runtime_spec/v1/spec.proto

# Resolve Go module dependencies
RUN go mod tidy

# Build the Go binary
RUN CGO_ENABLED=0 GOOS=linux go build -o rest-proxy *.go

# Second stage: lightweight runtime image
FROM alpine:3.20

WORKDIR /app
COPY --from=builder /app/rest-proxy .

# Mount containerd socket
VOLUME ["/run/containerd"]

EXPOSE 8080
ENTRYPOINT ["/app/rest-proxy"]
