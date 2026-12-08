//go:build integration

package repository

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (s *AccountRepoSuite) TestSetTempUnschedulableSkipsExemptAccounts() {
	cases := []struct {
		name   string
		extra  map[string]any
		exempt bool
	}{
		{"none", nil, false},
		{"false", map[string]any{"temp_unschedulable_exempt": false}, false},
		{"bool-true", map[string]any{"temp_unschedulable_exempt": true}, true},
		{"string-true", map[string]any{"temp_unschedulable_exempt": "TRUE"}, true},
		{"number-one", map[string]any{"temp_unschedulable_exempt": 1}, true},
	}
	until := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	for _, tc := range cases {
		account := mustCreateAccount(s.T(), s.client, &service.Account{Name: "acc-exempt-" + tc.name, Extra: tc.extra})
		s.Require().Equal(tc.exempt, account.IsTempUnschedulableExempt(), tc.name)
		s.Require().NoError(s.repo.SetTempUnschedulable(s.ctx, account.ID, until, "upstream 502"))

		got, err := s.repo.GetByID(s.ctx, account.ID)
		s.Require().NoError(err)
		if tc.exempt {
			s.Require().Nil(got.TempUnschedulableUntil, tc.name)
			s.Require().True(got.IsSchedulable(), tc.name)
		} else {
			s.Require().NotNil(got.TempUnschedulableUntil, tc.name)
			s.Require().False(got.IsSchedulable(), tc.name)
		}
	}
}
