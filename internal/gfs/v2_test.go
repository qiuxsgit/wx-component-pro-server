package gfs

import "testing"

func TestV2Example(t *testing.T) {
	c, err := New(Config{URL: "https://gfs.example.com", AppID: "demo", AppSecret: "demo-secret"})
	if err != nil {
		t.Fatal(err)
	}
	got := c.readURL("/v2/read/", 42, 1800000000, 3600, false)
	const want = "https://gfs.example.com/v2/read/eyJmaWxlSWQiOjQyfQ?appId=demo&timestamp=1800000000&expire=3600&signature=9ecfeb387f32bc2d1bd48f1de81d15599c36b1fffe4c955b4e27c043782964fe"
	if got != want {
		t.Fatal("GFS V2 signature differs from 661a7d4 example")
	}
}
