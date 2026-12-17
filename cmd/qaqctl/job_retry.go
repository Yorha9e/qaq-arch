package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
)

type jobRetryOptions struct {
	jobID    string
	tenantID string
	reason   string
	actor    string
}

func runJobRetry(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	var request jobRetryOptions
	flags := newFlagSet("job retry")
	flags.StringVar(&request.jobID, "job-id", "", "job ID")
	flags.StringVar(&request.tenantID, "tenant", "", "tenant ID")
	flags.StringVar(&request.reason, "reason", "", "retry reason")
	flags.StringVar(&request.actor, "actor", strings.TrimSpace(os.Getenv("QAQ_ACTOR")), "operator identity for audit (defaults to QAQ_ACTOR)")
	if err := flags.Parse(args); err != nil {
		return nil, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return nil, badRequest("%v", err)
	}
	request.jobID = strings.TrimSpace(request.jobID)
	request.tenantID = strings.TrimSpace(request.tenantID)
	request.reason = strings.TrimSpace(request.reason)
	request.actor = strings.TrimSpace(request.actor)
	if request.jobID == "" {
		return nil, badRequest("job-id is required")
	}
	if request.tenantID == "" {
		return nil, badRequest("tenant is required")
	}
	if request.reason == "" || utf8.RuneCountInString(request.reason) > 1024 {
		return nil, badRequest("reason must contain between 1 and 1024 characters")
	}

	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	if err := requireAdminTransport(deployment, options); err != nil {
		return nil, apierr.New(apierr.CodeForbidden, err.Error())
	}
	connection, err := dialQAQ(deployment.Services.Qaqd.WorkerTarget, deployment, options)
	if err != nil {
		return nil, internalError("%v", err)
	}
	defer func() { _ = connection.Close() }()
	rpcCtx, requestContext := rpcContext(ctx, deployment, request.tenantID, "", "")
	if request.actor != "" {
		requestContext.ActorOrServiceIdentity = request.actor
	}
	response, err := workerv1.NewWorkerCommandClient(connection).RetryJob(rpcCtx, &workerv1.RetryJobRequest{
		Context:       requestContext,
		JobId:         request.jobID,
		Reason:        request.reason,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		return nil, err
	}
	if response == nil || response.GetJob() == nil {
		return nil, internalError("worker returned no retry result")
	}
	return marshalProto(response)
}
