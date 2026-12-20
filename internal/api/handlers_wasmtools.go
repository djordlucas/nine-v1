package api

import (
	"context"
	"encoding/json"
	"strings"

	"nine/internal/api/apigen"
)

// Generated (agent-written) Wasm tool endpoints (adr/wasm-agent-tools.md §6).
// Each maps onto one op of the daemon's wasm_tools verb.

// wasmToolsOp calls one wasm_tools op on the daemon and decodes the JSON reply.
func (s *Server) wasmToolsOp(cl interface {
	WasmTools(op, hash, input string) (string, error)
}, op, hash, input string, out any) error {
	text, err := cl.WasmTools(op, hash, input)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), out)
}

func (s *Server) ListGeneratedTools(ctx context.Context, request apigen.ListGeneratedToolsRequestObject) (apigen.ListGeneratedToolsResponseObject, error) {
	cl, err := s.getDaemonClient()
	if err != nil {
		return apigen.ListGeneratedTools503JSONResponse(
			errorBody("service_unavailable", err.Error(), nil)), nil
	}
	defer cl.Close()

	var reply struct {
		Tools []struct {
			Hash      string `json:"hash"`
			Format    string `json:"format"`
			Size      int    `json:"size"`
			Author    string `json:"author"`
			CreatedAt string `json:"created_at"`
			Revoked   bool   `json:"revoked"`
			Runs      int    `json:"runs"`
		} `json:"tools"`
	}
	if err := s.wasmToolsOp(cl, "list", "", "", &reply); err != nil {
		return apigen.ListGeneratedTools500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	data := make([]apigen.GeneratedToolMeta, 0, len(reply.Tools))
	for _, t := range reply.Tools {
		revoked := t.Revoked
		data = append(data, apigen.GeneratedToolMeta{
			Hash:      t.Hash,
			Format:    apigen.GeneratedToolMetaFormat(t.Format),
			Size:      t.Size,
			Author:    t.Author,
			CreatedAt: t.CreatedAt,
			Revoked:   &revoked,
			Runs:      t.Runs,
		})
	}
	return apigen.ListGeneratedTools200JSONResponse{Data: data}, nil
}

func (s *Server) GetGeneratedTool(ctx context.Context, request apigen.GetGeneratedToolRequestObject) (apigen.GetGeneratedToolResponseObject, error) {
	if request.Hash == "" {
		return apigen.GetGeneratedTool400JSONResponse(
			errorBody("invalid_request", "missing tool hash", nil)), nil
	}
	cl, err := s.getDaemonClient()
	if err != nil {
		return apigen.GetGeneratedTool503JSONResponse(
			errorBody("service_unavailable", err.Error(), nil)), nil
	}
	defer cl.Close()

	var meta apigen.GeneratedToolMeta
	text, err := cl.WasmTools("get", request.Hash, "")
	if err != nil {
		if strings.Contains(err.Error(), "bad tool hash") {
			return apigen.GetGeneratedTool400JSONResponse(
				errorBody("invalid_request", err.Error(), nil)), nil
		}
		if strings.Contains(err.Error(), "no tool") {
			return apigen.GetGeneratedTool404JSONResponse(
				errorBody("not_found", err.Error(), nil)), nil
		}
		return apigen.GetGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	if err := json.Unmarshal([]byte(text), &meta); err != nil {
		return apigen.GetGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	if meta.Format == "" {
		meta.Format = apigen.Wasip1
	}
	return apigen.GetGeneratedTool200JSONResponse(meta), nil
}

func (s *Server) GetGeneratedToolSource(ctx context.Context, request apigen.GetGeneratedToolSourceRequestObject) (apigen.GetGeneratedToolSourceResponseObject, error) {
	if request.Hash == "" {
		return apigen.GetGeneratedToolSource400JSONResponse(
			errorBody("invalid_request", "missing tool hash", nil)), nil
	}
	cl, err := s.getDaemonClient()
	if err != nil {
		return apigen.GetGeneratedToolSource503JSONResponse(
			errorBody("service_unavailable", err.Error(), nil)), nil
	}
	defer cl.Close()

	var reply struct {
		Hash   string `json:"hash"`
		Source string `json:"source"`
	}
	text, err := cl.WasmTools("source", request.Hash, "")
	if err != nil {
		if strings.Contains(err.Error(), "bad tool hash") {
			return apigen.GetGeneratedToolSource400JSONResponse(
				errorBody("invalid_request", err.Error(), nil)), nil
		}
		if strings.Contains(err.Error(), "no tool") {
			return apigen.GetGeneratedToolSource404JSONResponse(
				errorBody("not_found", err.Error(), nil)), nil
		}
		return apigen.GetGeneratedToolSource500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		return apigen.GetGeneratedToolSource500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	return apigen.GetGeneratedToolSource200JSONResponse{
		Hash:   reply.Hash,
		Source: reply.Source,
	}, nil
}

func (s *Server) RunGeneratedTool(ctx context.Context, request apigen.RunGeneratedToolRequestObject) (apigen.RunGeneratedToolResponseObject, error) {
	if request.Hash == "" {
		return apigen.RunGeneratedTool400JSONResponse(
			errorBody("invalid_request", "missing tool hash", nil)), nil
	}
	input := ""
	if request.Body != nil && request.Body.Input != nil {
		input = *request.Body.Input
	}
	cl, err := s.getDaemonClient()
	if err != nil {
		return apigen.RunGeneratedTool503JSONResponse(
			errorBody("service_unavailable", err.Error(), nil)), nil
	}
	defer cl.Close()

	var reply struct {
		Hash   string `json:"hash"`
		Output string `json:"output"`
	}
	text, err := cl.WasmTools("run", request.Hash, input)
	if err != nil {
		if strings.Contains(err.Error(), "bad tool hash") {
			return apigen.RunGeneratedTool400JSONResponse(
				errorBody("invalid_request", err.Error(), nil)), nil
		}
		if strings.Contains(err.Error(), "no tool") || strings.Contains(err.Error(), "revoked") {
			return apigen.RunGeneratedTool404JSONResponse(
				errorBody("not_found", err.Error(), nil)), nil
		}
		return apigen.RunGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		return apigen.RunGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	return apigen.RunGeneratedTool200JSONResponse{
		Hash:   reply.Hash,
		Output: reply.Output,
	}, nil
}

func (s *Server) RevokeGeneratedTool(ctx context.Context, request apigen.RevokeGeneratedToolRequestObject) (apigen.RevokeGeneratedToolResponseObject, error) {
	if request.Hash == "" {
		return apigen.RevokeGeneratedTool400JSONResponse(
			errorBody("invalid_request", "missing tool hash", nil)), nil
	}
	cl, err := s.getDaemonClient()
	if err != nil {
		return apigen.RevokeGeneratedTool503JSONResponse(
			errorBody("service_unavailable", err.Error(), nil)), nil
	}
	defer cl.Close()

	text, err := cl.WasmTools("revoke", request.Hash, "")
	if err != nil {
		if strings.Contains(err.Error(), "bad tool hash") {
			return apigen.RevokeGeneratedTool400JSONResponse(
				errorBody("invalid_request", err.Error(), nil)), nil
		}
		if strings.Contains(err.Error(), "no tool") {
			return apigen.RevokeGeneratedTool404JSONResponse(
				errorBody("not_found", err.Error(), nil)), nil
		}
		return apigen.RevokeGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	var reply struct {
		Hash    string `json:"hash"`
		Revoked bool   `json:"revoked"`
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		return apigen.RevokeGeneratedTool500JSONResponse(
			errorBody("server_error", err.Error(), nil)), nil
	}
	return apigen.RevokeGeneratedTool200JSONResponse{
		Hash:    reply.Hash,
		Revoked: reply.Revoked,
	}, nil
}
