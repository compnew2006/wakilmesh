package client

import (
	"context"
	"encoding/json"
	"fmt"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/task"
)

// ClaimReview asks the maestro for an open review seat on the
// task (SMAT self-claim, owner order 2026-12-28). The claim
// grants nothing by itself: the maestro seats this member only
// when eligible and a quorum seat is missing, and answers with
// the sealed review.request (or a refusal notice naming why).
func (c *Client) ClaimReview(ctx context.Context, taskID, idempotencyKey string) (SendResult, error) {
	if taskID == "" || len(taskID) > 128 {
		return SendResult{}, fmt.Errorf("client: review claim task id required (max 128 bytes)")
	}
	payload, err := json.Marshal(task.ReviewClaim{TaskID: taskID})
	if err != nil {
		return SendResult{}, err
	}
	return c.Send(ctx, SendParams{
		To: c.maestroName, Type: protocol.MessageReviewClaim,
		TaskID: taskID, Scope: protocol.ScopePairwise,
		IdempotencyKey: idempotencyKey, Payload: payload,
	})
}
