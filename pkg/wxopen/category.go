package wxopen

import (
	"context"
	"errors"
	"io"
	"net/url"
)

type Category struct {
	First       int    `json:"first"`
	FirstName   string `json:"first_name"`
	Second      int    `json:"second"`
	SecondName  string `json:"second_name"`
	AuditStatus int    `json:"audit_status"`
	AuditReason string `json:"audit_reason"`
}

type CategoryList struct {
	Categories    []Category `json:"categories"`
	Limit         int        `json:"limit"`
	Quota         int        `json:"quota"`
	CategoryLimit int        `json:"category_limit"`
}

type CategoryDocument struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type CategoryOption struct {
	First      int                  `json:"first"`
	FirstName  string               `json:"first_name"`
	Second     int                  `json:"second"`
	SecondName string               `json:"second_name"`
	Sensitive  bool                 `json:"sensitive"`
	Remark     string               `json:"remark"`
	Groups     [][]CategoryDocument `json:"groups"`
}

type AuditCategory struct {
	FirstID     int    `json:"first_id"`
	FirstClass  string `json:"first_class"`
	SecondID    int    `json:"second_id"`
	SecondClass string `json:"second_class"`
	ThirdID     int    `json:"third_id,omitempty"`
	ThirdClass  string `json:"third_class,omitempty"`
}

type Certificate struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type CategoryInput struct {
	First        int           `json:"first"`
	Second       int           `json:"second"`
	Certificates []Certificate `json:"certificates"`
}

func (c *Client) Categories(ctx context.Context, token string) (*CategoryList, error) {
	var list CategoryList
	err := c.GetJSON(ctx, "/cgi-bin/wxopen/getcategory", url.Values{"access_token": {token}}, &list)
	if list.Categories == nil {
		list.Categories = []Category{}
	}
	return &list, err
}

// CategoryOptions 扁平化一级和二级类目，保留微信返回的资质分组。
func (c *Client) CategoryOptions(ctx context.Context, token string) ([]CategoryOption, error) {
	var out struct {
		List struct {
			Categories []struct {
				ID, Level, Father int
				Name              string
				Sensitive         int `json:"sensitive_type"`
				Qualify           struct {
					Remark string
					Groups []struct {
						Documents []CategoryDocument `json:"inner_list"`
					} `json:"exter_list"`
				}
			}
		} `json:"categories_list"`
	}
	if err := c.GetJSON(ctx, "/cgi-bin/wxopen/getallcategories", url.Values{"access_token": {token}}, &out); err != nil {
		return nil, err
	}
	names := map[int]string{}
	for _, item := range out.List.Categories {
		if item.Level == 1 {
			names[item.ID] = item.Name
		}
	}
	options := []CategoryOption{}
	for _, item := range out.List.Categories {
		if item.Level != 2 {
			continue
		}
		opt := CategoryOption{
			First: item.Father, FirstName: names[item.Father], Second: item.ID, SecondName: item.Name,
			Sensitive: item.Sensitive == 1, Remark: item.Qualify.Remark, Groups: [][]CategoryDocument{},
		}
		for _, group := range item.Qualify.Groups {
			if len(group.Documents) > 0 {
				opt.Groups = append(opt.Groups, group.Documents)
			}
		}
		options = append(options, opt)
	}
	return options, nil
}

func (c *Client) AuditCategories(ctx context.Context, token string) ([]AuditCategory, error) {
	var out struct {
		List []AuditCategory `json:"category_list"`
	}
	err := c.GetJSON(ctx, "/wxa/get_category", url.Values{"access_token": {token}}, &out)
	if out.List == nil {
		out.List = []AuditCategory{}
	}
	return out.List, err
}

func (c *Client) ChangeCategory(ctx context.Context, token, action string, in CategoryInput) error {
	item := map[string]any{"first": in.First, "second": in.Second}
	if len(in.Certificates) > 0 && action != "delete" {
		item["certicates"] = in.Certificates // 微信字段名沿用此拼写
	}
	switch action {
	case "add":
		item = map[string]any{"categories": []any{item}}
	case "modify", "delete":
	default:
		return errors.New("未知类目操作")
	}
	var out struct {
		ErrCode *int `json:"errcode"`
	}
	if err := c.PostJSON(ctx, "/cgi-bin/wxopen/"+action+"category", url.Values{"access_token": {token}}, item, &out); err != nil {
		return err
	}
	if out.ErrCode == nil {
		return errors.New("微信未返回类目操作结果")
	}
	return nil
}

func (c *Client) UploadCategoryFile(ctx context.Context, token, name string, file io.Reader) (string, error) {
	out, err := c.officialMultipart(ctx, token, "image", name, "", "", "/cgi-bin/media/upload", file)
	if err == nil && out.MediaID == "" {
		return "", errors.New("微信未返回资质图片标识")
	}
	return out.MediaID, err
}
