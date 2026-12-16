//go:build integration

package repository

import (
	"time"

	"github.com/google/uuid"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (s *UsageLogRepoSuite) TestInterruptedWaiverRoundTrip() {
	user := mustCreateUser(s.T(), s.client, &service.User{Email: "interrupted-waiver@test.com"})
	apiKey := mustCreateApiKey(s.T(), s.client, &service.APIKey{UserID: user.ID, Key: "sk-interrupted-waiver", Name: "k"})
	account := mustCreateAccount(s.T(), s.client, &service.Account{Name: "acc-interrupted-waiver"})

	waived := &service.UsageLog{
		UserID: user.ID, APIKeyID: apiKey.ID, AccountID: account.ID,
		RequestID: uuid.New().String(), Model: "gemini-4-neon",
		InputTokens: 16776, OutputTokens: 2705, UsageEstimated: true,
		InterruptedBillingWaived: true, InterruptedWaivedCost: 0.0182,
		CreatedAt: time.Now(),
	}
	_, err := s.repo.Create(s.ctx, waived)
	s.Require().NoError(err)
	got, err := s.repo.GetByID(s.ctx, waived.ID)
	s.Require().NoError(err)
	s.Require().True(got.InterruptedBillingWaived)
	s.Require().InDelta(0.0182, got.InterruptedWaivedCost, 1e-10)
	s.Require().True(got.UsageEstimated)
	s.Require().Equal(2705, got.OutputTokens)
	s.Require().Zero(got.ActualCost)

	plain := s.createUsageLog(user, apiKey, account, 1, 1, 0.5, time.Now())
	got, err = s.repo.GetByID(s.ctx, plain.ID)
	s.Require().NoError(err)
	s.Require().False(got.InterruptedBillingWaived)
	s.Require().Zero(got.InterruptedWaivedCost)
}
