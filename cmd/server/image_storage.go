package main

import (
	"context"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func imageStorage(settings *platformsetting.Repository) func(context.Context) (imagejob.Storage, error) {
	return func(ctx context.Context) (imagejob.Storage, error) {
		c, err := settings.Storage(ctx)
		if err != nil {
			return nil, err
		}
		return imagejob.PlatformStorage{Service: c}, nil
	}
}
