package officialcontent

import (
	"encoding/json"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func articleFixture(t *testing.T, value string) wxopen.OfficialArticle {
	t.Helper()
	var article wxopen.OfficialArticle
	if err := json.Unmarshal([]byte(value), &article); err != nil {
		t.Fatal(err)
	}
	return article
}

func TestDraftRevisionIgnoresTemporaryURLs(t *testing.T) {
	first := articleFixture(t, `{"title":"标题","url":"https://old","thumb_url":"https://thumb-old","thumb_media_id":"cover-1"}`)
	second := articleFixture(t, `{"title":"标题","url":"https://new","thumb_url":"https://thumb-new","thumb_media_id":"cover-1"}`)
	if articleRevision(first) != articleRevision(second) {
		t.Fatal("temporary URLs changed revision")
	}
	second["thumb_media_id"] = json.RawMessage(`"cover-2"`)
	if articleRevision(first) == articleRevision(second) {
		t.Fatal("a different cover must change revision")
	}
}

func TestDraftUpdatePreservesOriginalAndClearsOldCoverCrop(t *testing.T) {
	original := articleFixture(t, `{"title":"标题","content":"<section>原正文</section>","thumb_media_id":"cover-1","pic_crop_1_1":"0_0_1_1","cover_info":{"crop_percent_list":[{"ratio":"1_1"}]},"url":"temporary"}`)
	patch := articleFixture(t, `{"title":"新标题","thumb_media_id":"cover-2"}`)
	changed := mergeArticle(original, patch)
	if string(changed["title"]) != `"新标题"` || string(changed["content"]) != `"<section>原正文</section>"` || changed["pic_crop_1_1"] != nil || changed["cover_info"] != nil || changed["url"] != nil {
		t.Fatalf("unexpected merged draft: %v", changed)
	}
	same := mergeArticle(original, articleFixture(t, `{"title":"更新"}`))
	if string(same["pic_crop_1_1"]) != `"0_0_1_1"` {
		t.Fatal("unchanged cover lost its crop")
	}
}
