package client

import (
	"context"
	"fmt"
)

// The API fixes the user-terminals page size at 100. maxFleetPages is a
// runaway backstop: 100 * 200 = 20k terminals, far past any real account.
const (
	fleetPageSize = 100
	maxFleetPages = 200
)

// UserTerminal is a dish and the routers bonded to it. DeviceID is the
// userTerminalId, which is the identifier every other system keys off.
type UserTerminal struct {
	DeviceID          string   `json:"userTerminalId"`
	Nickname          *string  `json:"nickname"`
	ServiceLineNumber *string  `json:"serviceLineNumber"`
	Routers           []Router `json:"routers"`
}

// Router is one router bonded to a user terminal, and the config it is
// currently assigned to (nil when it has none).
type Router struct {
	RouterID string  `json:"routerId"`
	Nickname *string `json:"nickname"`
	ConfigID *string `json:"configId"`
}

// ServiceLine is a subscription line on the account.
type ServiceLine struct {
	ServiceLineNumber  string  `json:"serviceLineNumber"`
	Nickname           *string `json:"nickname"`
	ProductReferenceID string  `json:"productReferenceId"`
	OptInProductID     *string `json:"optInProductId"`
	Active             bool    `json:"active"`
	StartDate          *string `json:"startDate"`
	EndDate            *string `json:"endDate"`
}

// ListUserTerminals pages through every user terminal on the account.
func (c *Client) ListUserTerminals(ctx context.Context) ([]UserTerminal, error) {
	var all []UserTerminal
	for page := 0; page < maxFleetPages; page++ {
		var body struct {
			Results []UserTerminal `json:"results"`
			// A missing flag is inferred from a short page below, so a
			// malformed response stops pagination instead of looping forever.
			IsLastPage *bool `json:"isLastPage"`
		}
		err := c.callJSON(ctx, request{
			method: "GET",
			path:   fmt.Sprintf("/public/v2/user-terminals?page=%d", page),
		}, &body)
		if err != nil {
			return nil, err
		}
		all = append(all, body.Results...)
		if isLastPage(body.IsLastPage, len(body.Results)) {
			break
		}
	}
	return all, nil
}

// ListServiceLines pages through every service line on the account.
func (c *Client) ListServiceLines(ctx context.Context) ([]ServiceLine, error) {
	var all []ServiceLine
	for page := 0; page < maxFleetPages; page++ {
		var body struct {
			Results    []ServiceLine `json:"results"`
			IsLastPage *bool         `json:"isLastPage"`
			TotalCount int64         `json:"totalCount"`
		}
		err := c.callJSON(ctx, request{
			method: "GET",
			path:   fmt.Sprintf("/public/v2/service-lines?page=%d", page),
		}, &body)
		if err != nil {
			return nil, err
		}
		all = append(all, body.Results...)
		if isLastPage(body.IsLastPage, len(body.Results)) {
			break
		}
	}
	return all, nil
}

func isLastPage(flag *bool, count int) bool {
	if flag != nil {
		return *flag
	}
	return count < fleetPageSize
}
