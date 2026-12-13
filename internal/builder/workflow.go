package builder

import (
	"errors"
	"fmt"
	"strings"
)

// WorkflowRequest configures a generated GitHub Actions workflow.
type WorkflowRequest struct {
	BaseURL     string
	FullName    string
	Branch      string
	ProjectSlug string
	InstallCmd  string
	BuildCmd    string
	StartCmd    string
	OutputDir   string
}

// GenerateWorkflow returns a GitHub Actions workflow for remote builds.
func GenerateWorkflow(req WorkflowRequest) (string, error) {
	if strings.TrimSpace(req.FullName) == "" {
		return "", errors.New("builder: repository full name is required")
	}
	if strings.TrimSpace(req.ProjectSlug) == "" {
		return "", errors.New("builder: project slug is required")
	}
	branch := req.Branch
	if branch == "" {
		branch = "main"
	}
	base := strings.TrimRight(req.BaseURL, "/")
	overrides := ""
	if req.InstallCmd != "" {
		overrides += fmt.Sprintf(" --env %q", "RAILPACK_INSTALL_CMD="+req.InstallCmd)
	}
	if req.BuildCmd != "" {
		overrides += fmt.Sprintf(" --build-cmd %q", req.BuildCmd)
	}
	if req.StartCmd != "" {
		overrides += fmt.Sprintf(" --start-cmd %q", req.StartCmd)
	}
	if req.OutputDir != "" {
		overrides += fmt.Sprintf(" --env %q", "RAILPACK_SPA_OUTPUT_DIR="+req.OutputDir)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `name: Drydock Deploy

on:
  push:
    branches:
      - %s
  workflow_dispatch:

permissions:
  contents: read
  packages: write

env:
  DRYDOCK_URL: ${{ secrets.DRYDOCK_URL }}
  DRYDOCK_WEBHOOK_SECRET: ${{ secrets.DRYDOCK_WEBHOOK_SECRET }}

jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Resolve image name
        id: meta
        run: echo "image=ghcr.io/${GITHUB_REPOSITORY,,}:${GITHUB_SHA}" >> "$GITHUB_OUTPUT"
      - uses: docker/setup-buildx-action@v3
      - name: Log in to GHCR
        uses: docker/login-action@v3
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - name: Build Dockerfile
        if: ${{ hashFiles('Dockerfile') != '' }}
        run: docker buildx build --push --tag "${{ steps.meta.outputs.image }}" --file Dockerfile .
      - name: Start BuildKit
        if: ${{ hashFiles('Dockerfile') == '' }}
        run: docker run --rm --privileged --detach --name buildkit moby/buildkit:latest
      - name: Install Railpack
        if: ${{ hashFiles('Dockerfile') == '' }}
        run: curl -sSL https://railpack.com/install.sh | sh
      - name: Build with Railpack
        if: ${{ hashFiles('Dockerfile') == '' }}
        env:
          BUILDKIT_HOST: docker-container://buildkit
        run: railpack build --name "${{ steps.meta.outputs.image }}" --cache-key "${{ github.repository }}" --progress plain%s .
      - name: Push image
        if: ${{ hashFiles('Dockerfile') == '' }}
        run: docker push "${{ steps.meta.outputs.image }}"
      - name: Notify Drydock
        if: success() && env.DRYDOCK_URL != ''
        run: |
          body=$(jq -cn --arg project %q --arg image "${{ steps.meta.outputs.image }}" --arg commit "$GITHUB_SHA" --arg branch %q '{project:$project,image:$image,commit:$commit,branch:$branch}')
          signature="sha256=$(printf '%%s' "$body" | openssl dgst -sha256 -hmac "$DRYDOCK_WEBHOOK_SECRET" -r | cut -d ' ' -f1)"
          curl --fail --silent --show-error --retry 3 \
            --request POST "$DRYDOCK_URL/api/webhooks/build" \
            --header "Content-Type: application/json" \
            --header "X-Drydock-Signature: $signature" \
            --data "$body"
`, branch, overrides, req.ProjectSlug, branch)
	if base != "" {
		b.WriteString("\n# Drydock endpoint: " + base + "\n")
	}
	return b.String(), nil
}
