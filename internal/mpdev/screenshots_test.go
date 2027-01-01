package mpdev_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func (f *fakeVersions) FillAuditScreenshot(_ context.Context, previous *mpversion.Version, raw string, evidence mpversion.AuditEvidence) (bool, error) {
	for _, v := range f.rows {
		if v.ID == previous.ID && v.AuthorizerAppID == previous.AuthorizerAppID && v.AuditID == previous.AuditID && v.Stage == mpversion.StageAuditFail && v.AuditScreenshot == previous.AuditScreenshot && v.AuditEvidence == previous.AuditEvidence {
			v.AuditScreenshot, v.AuditEvidence = raw, evidence
			return true, nil
		}
	}
	return false, nil
}

type screenshotQueue struct {
	mpdev.ScreenshotRepository
	ensure func(mpversion.ScreenshotKey) error
}

type workerQueue struct {
	mpdev.ScreenshotRepository
	job                 mpversion.ScreenshotJob
	checkErr, finishErr error
	result              *mpversion.ScreenshotResult
}

func (q *workerQueue) Claim(_ context.Context, _ time.Time) (*mpversion.ScreenshotJob, error) {
	if q.job.ID == 0 {
		return nil, nil
	}
	j := q.job
	return &j, nil
}

func (q *workerQueue) CheckScreenshot(_ context.Context, j mpversion.ScreenshotJob) error {
	if j != q.job {
		return mpversion.ErrScreenshotStale
	}
	return q.checkErr
}

func (q *workerQueue) Finish(_ context.Context, j mpversion.ScreenshotJob, r mpversion.ScreenshotResult) error {
	if j != q.job {
		return mpversion.ErrScreenshotStale
	}
	q.result = &r
	return q.finishErr
}

type screenshotStorage struct {
	mpdev.ScreenshotFiles
	save func(string, string, []byte) (filestorage.File, error)
}

func (s screenshotStorage) Save(_ context.Context, dir, name string, data []byte) (filestorage.File, error) {
	return s.save(dir, name, data)
}

func TestScreenshotWorker(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	var p, j, large bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&large, image.NewGray(image.Rect(0, 0, 5000, 5001))); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		attempt           int
		image             []byte
		fetchErr, saveErr error
		wantExt           string
		wantID            int64
		delay             time.Duration
	}{
		{"PNG", 1, p.Bytes(), nil, nil, ".png", 42, 0},
		{"租约接管 JPEG", 2, j.Bytes(), nil, nil, ".jpg", 42, 0},
		{"JSON 伪图", 1, []byte(`{"errcode":0}`), nil, nil, "", 0, 0},
		{"HTML", 1, []byte(`<html>`), nil, nil, "", 0, 0},
		{"截断图片", 1, p.Bytes()[:p.Len()-10], nil, nil, "", 0, 0},
		{"超长图片", 1, append(p.Bytes(), make([]byte, 10<<20)...), nil, nil, "", 0, 0},
		{"超过 2500 万像素", 1, large.Bytes(), nil, nil, "", 0, 0},
		{"无权", 1, nil, &wxopen.APIError{ErrCode: 48001}, nil, "", 0, 0},
		{"素材不可用", 1, nil, wxopen.ErrInvalidMaterial, nil, "", 0, 0},
		{"网络故障", 1, nil, context.DeadlineExceeded, nil, "", 0, 10 * time.Second},
		{"微信忙", 2, nil, &wxopen.APIError{ErrCode: -1}, nil, "", 0, 60 * time.Second},
		{"存储临时故障", 2, p.Bytes(), nil, filestorage.ErrUnavailable, ".png", 0, 60 * time.Second},
		{"存储未配置", 1, p.Bytes(), nil, filestorage.ErrNotConfigured, ".png", 0, 0},
		{"三次失败", 3, p.Bytes(), nil, filestorage.ErrUnavailable, ".png", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				q := newWorkerQueue()
				q.job.Attempts = tc.attempt
				gotExt := ""
				svc := mpdev.NewService(mpdev.Deps{Screenshots: q, Profiles: &fakeProfiles{accountType: 2}, AuthToken: fakeAuthToken{value: "auth"}, Logger: discardLogger(),
					ScreenshotMaterial: func(ctx context.Context, token, id string) (wxopen.OfficialMaterial, error) {
						deadline, ok := ctx.Deadline()
						if token != "auth" || id != "A" || !ok || deadline.After(start.Add(45*time.Second)) {
							t.Fatal("素材请求的授权、ID 或预算错误")
						}
						return wxopen.OfficialMaterial{Bytes: tc.image, ContentType: "image/png"}, tc.fetchErr
					},
					ScreenshotFiles: func(context.Context) (mpdev.ScreenshotFiles, error) {
						return screenshotStorage{save: func(dir, name string, data []byte) (filestorage.File, error) {
							if dir != "wxcp-mp-audit/8/9" || !bytes.Equal(data, tc.image) {
								t.Fatal("错误目录或内容")
							}
							gotExt = name[strings.LastIndex(name, "."):]
							return filestorage.File{ID: 42}, tc.saveErr
						}}, nil
					},
				})
				did, err := svc.ProcessScreenshot(t.Context())
				want := mpversion.ScreenshotResult{FileID: tc.wantID}
				if tc.delay > 0 {
					want.RetryAt = start.Add(tc.delay)
				}
				if err != nil || !did || gotExt != tc.wantExt || q.result == nil || *q.result != want {
					t.Fatalf("处理=%v, err=%v, 文件=%q, 结果=%+v, want=%+v", did, err, gotExt, q.result, want)
				}
			})
		})
	}
}

func TestScreenshotWorkerLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int32
		var ready atomic.Bool
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			mpdev.RunScreenshotWorkers(ctx, func(ctx context.Context) (*mpdev.Service, error) {
				calls.Add(1)
				if !ready.Load() {
					return nil, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}, discardLogger())
		}()
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("初始并发 %d", calls.Load())
		}
		ready.Store(true)
		time.Sleep(1999 * time.Millisecond)
		if calls.Load() != 2 {
			t.Fatal("空闲轮询过快")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if calls.Load() != 4 {
			t.Fatal("未重新获取当前服务")
		}
		cancel()
		<-stopped
	})
}

func newWorkerQueue() *workerQueue {
	return &workerQueue{job: mpversion.ScreenshotJob{ScreenshotKey: mpversion.ScreenshotKey{AppID: testAppID, VersionID: 8, AuditID: 9}, ScreenshotBinding: mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(100, 0)}, ID: 12, Position: 1, MediaID: "A", Attempts: 1, LeaseToken: "worker", LeaseUntil: time.Now().Add(90 * time.Second)}}
}

func TestScreenshotWorkerStale(t *testing.T) {
	for _, name := range []string{"无任务", "租约过期", "已重新提审", "下载期间换绑", "旧领取者写回"} {
		t.Run(name, func(t *testing.T) {
			q := newWorkerQueue()
			switch name {
			case "无任务":
				q.job.ID = 0
			case "租约过期":
				q.job.LeaseUntil = time.Now()
			case "已重新提审":
				q.checkErr = mpversion.ErrScreenshotStale
			case "旧领取者写回":
				q.finishErr = mpversion.ErrScreenshotStale
			}
			var fetch, save int
			svc := mpdev.NewService(mpdev.Deps{Screenshots: q, Profiles: &fakeProfiles{accountType: 2}, AuthToken: fakeAuthToken{value: "auth"}, Logger: discardLogger(),
				ScreenshotMaterial: func(context.Context, string, string) (wxopen.OfficialMaterial, error) {
					fetch++
					if name == "下载期间换绑" {
						q.checkErr = mpversion.ErrScreenshotStale
					}
					var data bytes.Buffer
					if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
						t.Fatal(err)
					}
					return wxopen.OfficialMaterial{Bytes: data.Bytes()}, nil
				}, ScreenshotFiles: func(context.Context) (mpdev.ScreenshotFiles, error) {
					return screenshotStorage{save: func(string, string, []byte) (filestorage.File, error) { save++; return filestorage.File{ID: 42}, nil }}, nil
				},
			})
			did, err := svc.ProcessScreenshot(t.Context())
			if err != nil || did != (name != "无任务") || (fetch == 1) != (name == "下载期间换绑" || name == "旧领取者写回") || (save == 1) != (name == "旧领取者写回") || (q.result != nil) != (name == "旧领取者写回") {
				t.Fatalf("处理=%v, err=%v, 下载=%d, 保存=%d, 结果=%+v", did, err, fetch, save, q.result)
			}
		})
	}
}

func (q screenshotQueue) Ensure(_ context.Context, key mpversion.ScreenshotKey) error {
	return q.ensure(key)
}

func TestScreenshotEnqueue(t *testing.T) {
	for _, tc := range []struct {
		name         string
		callback     bool
		query, event string
		writeErr     error
		want         int
	}{
		{"回调", true, "A|B", "", nil, 1},
		{"同步", false, "A|B", "", nil, 1},
		{"回调素材来源未核验", true, "", "raw", nil, 0},
		{"无图", true, "", "", nil, 0},
		{"空列表", false, " | ", "", nil, 0},
		{"落库失败", false, "A", "", context.DeadlineExceeded, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vs := &fakeVersions{updateErr: tc.writeErr}
			v := &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 9}
			if err := vs.Insert(t.Context(), v); err != nil {
				t.Fatal(err)
			}
			before := vs.rows[0]
			calls := 0
			q := screenshotQueue{ensure: func(k mpversion.ScreenshotKey) error {
				calls++
				if k.AppID != testAppID || k.VersionID != 1 || k.AuditID != 9 || vs.rows[0] == before || vs.rows[0].Stage != mpversion.StageAuditFail || vs.rows[0].AuditScreenshot != tc.query {
					t.Fatalf("未完成驳回落库就登记: %+v", k)
				}
				return errors.New("unsafe-upstream-error")
			}}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			wx := &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 9, Status: wxopen.AuditStatusRejected, ScreenShot: tc.query}}
			svc := mpdev.NewService(mpdev.Deps{Versions: vs, Screenshots: q, Wx: wx, AuthToken: fakeAuthToken{value: "token"}, Profiles: &fakeProfiles{accountType: 2}, Logger: logger})
			var err error
			if tc.callback {
				err = mpdev.NewAuditFailHandler(svc, logger).Handle(t.Context(), &callback.Message{AuthorizerAppid: testAppID, ScreenShot: tc.event})
			} else {
				_, err = svc.SyncFromWeixin(t.Context(), testAppID)
			}
			if !errors.Is(err, tc.writeErr) || calls != tc.want || strings.Contains(logs.String(), "unsafe-upstream-error") || strings.Contains(logs.String(), "A|B") {
				t.Fatalf("登记 %d 次, err=%v logs=%q", calls, err, logs.String())
			}
		})
	}
}

func TestScreenshotLate(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		callback              bool
		auditID               int64
		existing, query, want string
	}{
		{"同步同单", false, 9, "", "A|B", "A|B"},
		{"回调查单有图", true, 9, "", "A", "A"},
		{"仅无单号回调有图", true, 9, "", "", ""},
		{"不覆盖已有截图", false, 9, "old", "A", "old"},
		{"其他单不补到历史记录", false, 10, "", "A", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vs := &fakeVersions{}
			at := time.Unix(110, 0)
			v := &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageAuditFail, AuditID: 9, AuditedAt: &at,
				AuditScreenshot: tc.existing, AuditReason: "old reason", AutoRelease: true, AuditEvidence: mpversion.AuditEvidence{AuditScreenshotUnverified: true}}
			if err := vs.Insert(t.Context(), v); err != nil {
				t.Fatal(err)
			}
			wx := &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: tc.auditID, Status: wxopen.AuditStatusRejected, ScreenShot: tc.query, Reason: "new reason"}}
			var enqueued int
			q := screenshotQueue{ensure: func(k mpversion.ScreenshotKey) error {
				if k.AppID == testAppID && k.VersionID == v.ID && k.AuditID == 9 {
					if vs.rows[0].AuditScreenshotUnverified || vs.rows[0].AuditScreenshot != tc.query {
						t.Fatal("补写前登记")
					}
					enqueued++
				}
				return nil
			}}
			svc := mpdev.NewService(mpdev.Deps{Versions: vs, Screenshots: q, Wx: wx, AuthToken: fakeAuthToken{value: "token"}, Profiles: &fakeProfiles{accountType: 2}, Logger: discardLogger()})
			if tc.callback {
				h := mpdev.NewAuditFailHandler(svc, discardLogger())
				if err := h.Handle(t.Context(), &callback.Message{AuthorizerAppid: testAppID, FailTime: 120, ScreenShot: "callback-only"}); err != nil {
					t.Fatal(err)
				}
			} else if out, err := svc.SyncFromWeixin(t.Context(), testAppID); err != nil || tc.auditID == 9 && out.AuditApplied {
				t.Fatalf("重复应用审核: %+v %v", out, err)
			}
			got := vs.rows[0]
			if (enqueued == 1) != (tc.want != tc.existing) || got.AuditScreenshot != tc.want || got.AuditScreenshotUnverified != (tc.want == tc.existing) || got.Stage != mpversion.StageAuditFail || got.AuditReason != "old reason" || !got.AuditedAt.Equal(at) || wx.releaseCalls != 0 {
				t.Fatalf("补图结果不符: %+v, 发布 %d 次", got, wx.releaseCalls)
			}
		})
	}
}
