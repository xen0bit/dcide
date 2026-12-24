package mcpserver

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/flow"
)

// registerResources exposes the guide and the example flows, for clients
// that attach resources to a conversation rather than calling tools.
func (t *tools) registerResources(s *mcp.Server) {
	s.AddResource(&mcp.Resource{
		URI:         "dcide://guide",
		Name:        "guide",
		Title:       "How to ask dcide",
		Description: "When to use dcide, every question type's shape and answer, and the flow and test set file formats.",
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: instructions}}}, nil
	})

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "dcide://flow-example/{name}",
		Name:        "flow-example",
		Title:       "dcide example flow",
		Description: "A built-in example flow (support-triage, grade-memo, check-receipt, review-code, review-repo, review-repo-bundle) and its test set.",
		MIMEType:    "application/json",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		name := strings.TrimPrefix(req.Params.URI, "dcide://flow-example/")
		for _, ex := range flow.Examples() {
			if ex.Name != name {
				continue
			}
			files, err := exampleFiles(ex)
			if err != nil {
				return nil, err
			}
			var contents []*mcp.ResourceContents
			for _, f := range files {
				uri := req.Params.URI
				switch f.name {
				case ex.Flow:
				case ex.Tests:
					uri += "/tests"
				default:
					uri += "/" + f.name
				}
				contents = append(contents, &mcp.ResourceContents{URI: uri, MIMEType: "application/json", Text: f.text})
			}
			return &mcp.ReadResourceResult{Contents: contents}, nil
		}
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	})
}
