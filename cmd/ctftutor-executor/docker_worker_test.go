package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// U6：docker-worker 镜像的静态合同。只读 Dockerfile 文本，不构建镜像。
func TestDockerWorkerImageShipsFixedWorkerBinary(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "executor", "docker-worker.Dockerfile")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	for _, want := range []string{
		"FROM golang:1.26",
		"CGO_ENABLED=0",
		"./cmd/ctftutor-worker",
		"COPY --from=worker-builder /out/ctftutor-worker /opt/ctftutor/ctftutor-worker",
		"chmod 0555 /opt/ctftutor/ctftutor-worker",
		"FROM node:22-bookworm",
		"USER ${WORKER_UID}:${WORKER_GID}",
		"ARG WORKER_UID=10001",
		"ARG WORKER_GID=10001",
		"CMD [\"/opt/ctftutor/ctftutor-worker\"]",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("docker-worker.Dockerfile missing %q", want)
		}
	}
	// 构建上下文只取 worker 二进制的依赖闭包；整仓 COPY 会把前端/服务端与它们的
	// 本地配置一起带进构建阶段。
	for _, banned := range []string{
		"COPY . .", "docker.sock", "--privileged", "USER root",
		".env", ".env.", "jwt.key", "config.json", "secrets/", "*.pem",
	} {
		if strings.Contains(doc, banned) {
			t.Fatalf("docker-worker.Dockerfile must not contain %q", banned)
		}
	}
}
