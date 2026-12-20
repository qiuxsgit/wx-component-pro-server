package main

import (
	"context"
	"net/http"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/toapiswebhook"
)

func newToAPIsWebhook(models *oaedit.ModelRepository, jobs *oaclient.Client) http.Handler {
	if jobs == nil {
		return nil
	}
	return toapiswebhook.New(toapiswebhook.Deps{
		Keys: func(ctx context.Context, taskID string) ([]toapiswebhook.SigningKey, error) {
			provider, disabled, err := jobs.ToAPIsWebhookProvider(ctx, taskID)
			if err != nil || disabled {
				return nil, err
			}
			secrets, err := models.ToAPIsSigningSecrets(ctx, provider)
			if err != nil {
				return nil, err
			}
			var keys []toapiswebhook.SigningKey
			for id, values := range secrets {
				for _, secret := range values {
					keys = append(keys, toapiswebhook.SigningKey{ProviderID: id, Secret: secret})
				}
			}
			return keys, nil
		},
		Accept: func(ctx context.Context, provider int64, event toapiswebhook.Event) error {
			return jobs.ReceiveToAPIsWebhook(ctx, provider, event.ID, event.Task)
		},
	})
}
