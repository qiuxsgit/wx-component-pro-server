package officialcontent

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestPublishResultOrdering(t *testing.T) {
	job := PublishJob{Status: "processing", Articles: []wxopen.OfficialArticle{{}, {}}}
	outcome := wxopen.OfficialPublishResult{Status: 0, ArticleID: "group"}
	outcome.Detail.Items = []wxopen.OfficialPublishArticle{{Index: 2, URL: "https://mp.weixin.qq.com/s/example"}}
	if !applyPublishResult(&job, outcome) || job.Status != "succeeded" || articleText(job.Articles[1], "article_url") == "" {
		t.Fatalf("result was not applied: %+v", job)
	}
	if applyPublishResult(&job, wxopen.OfficialPublishResult{Status: 1}) || applyPublishResult(&job, wxopen.OfficialPublishResult{Status: 4}) {
		t.Fatal("delayed status changed a successful publication")
	}
	if !applyPublishResult(&job, wxopen.OfficialPublishResult{Status: 6}) || job.Status != "blocked" || job.ArticleID != "group" {
		t.Fatalf("blocking result lost publication details: %+v", job)
	}
	if applyPublishResult(&job, outcome) {
		t.Fatal("delayed success changed a blocked publication")
	}
}

func TestPublishCallbackPayload(t *testing.T) {
	result, err := parsePublishEvent([]byte("<xml><PublishEventInfo><publish_id>9007199254740993</publish_id><publish_status>4</publish_status><fail_idx>2</fail_idx></PublishEventInfo></xml>"))
	if err != nil || result.PublishID != "9007199254740993" || result.Status != 4 || len(result.Failed) != 1 || result.Failed[0] != 2 {
		t.Fatalf("unexpected result: %+v %v", result, err)
	}
}
