package gateway

import (
	"context"
	_ "embed"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	mcpAppResourceURI = "ui://handsetbridge/conversation-excerpt.html"
	mcpAppMIMEType    = "text/html;profile=mcp-app"
	mcpAppsExtension  = "io.modelcontextprotocol/ui"
)

//go:embed mcp_app/dist/index.html
var conversationExcerptHTML string

func registerMCPAppsResource(server *mcp.Server) {
	server.AddResource(&mcp.Resource{
		URI:         mcpAppResourceURI,
		Name:        "handsetbridge-conversation-excerpt",
		Title:       "HandsetBridge conversation excerpt",
		Description: "Read-only SMS search matches with optional nearby conversation context.",
		MIMEType:    mcpAppMIMEType,
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		principal, authenticated := principalFromContext(ctx)
		capabilities := req.ClientCapabilities()
		if !authenticated || !principal.MCPAppsEnabled || req.Params.URI != mcpAppResourceURI ||
			capabilities == nil {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		if _, supported := capabilities.Extensions[mcpAppsExtension]; !supported {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{
				URI:      mcpAppResourceURI,
				MIMEType: mcpAppMIMEType,
				Text:     conversationExcerptHTML,
			}},
		}, nil
	})
}
