package adminapi

import (
	"testing"
	"time"
)

func TestDashboardClassifiesStoredWeChatProfiles(t *testing.T) {
	subscription, legacySubscription, service := 0, 1, 2
	tests := []struct {
		accountType int
		serviceType *int
		categories  string
		want        dashboardAccountTypes
	}{
		{1, &subscription, "", dashboardAccountTypes{OfficialAccounts: 1}},
		{1, &legacySubscription, "", dashboardAccountTypes{OfficialAccounts: 1}},
		{1, &service, "", dashboardAccountTypes{ServiceAccounts: 1}},
		{1, nil, "", dashboardAccountTypes{Unknown: 1}},
		{2, nil, `[{"first":"工具","second":"天气"}]`, dashboardAccountTypes{MiniPrograms: 1}},
		{2, nil, `[{"first":"游戏","second":"休闲"}]`, dashboardAccountTypes{MiniGames: 1}},
		{2, nil, `[{"first":"文化互动","second":"互动娱乐"}]`, dashboardAccountTypes{Unknown: 1}},
		{2, nil, `[{"first":" "}]`, dashboardAccountTypes{Unknown: 1}},
		{2, nil, `[]`, dashboardAccountTypes{Unknown: 1}},
		{0, nil, "", dashboardAccountTypes{Unknown: 1}},
	}
	for _, tc := range tests {
		var got dashboardAccountTypes
		got.add(tc.accountType, tc.serviceType, []byte(tc.categories))
		if got != tc.want {
			t.Errorf("account type %d, categories %q: got %+v, want %+v", tc.accountType, tc.categories, got, tc.want)
		}
	}
}

func TestDashboardUsesShanghaiCalendarDays(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	start, series := dashboardDays(now, 7)
	if got := start.UTC(); !got.Equal(time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected first boundary %v", got)
	}
	if len(series) != 7 || series[0].Date != "2026-12-01" || series[6].Date != "2026-12-07" {
		t.Fatalf("unexpected series %+v", series)
	}
	before := time.Date(2026, 12, 6, 15, 59, 59, 999999000, time.UTC)
	if dashboardDayIndex(start, before) != 5 || dashboardDayIndex(start, before.Add(time.Microsecond)) != 6 {
		t.Fatal("midnight boundary is incorrect")
	}
}
