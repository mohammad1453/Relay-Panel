package core

import (
	"fmt"

	"relay/store"
	"relay/xui"
)

// BulkActions are the changes "Change many" can make.
var BulkActions = []string{"add", "remove", "move", "enable", "disable", "time", "data"}

// BulkExtra is what the "add time" and "add data" bulk changes add.
type BulkExtra struct {
	Seconds int64
	Bytes   int64
}

// PlanBulk works out, for each customer, what a bulk change would do or why
// it is skipped. Nothing is changed; this is the preview. It uses what 3X-UI
// reported at the last refresh; each change reads 3X-UI again when it runs.
func (s *Service) PlanBulk(who Who, ids []int64, action string, chosen []int, extra BulkExtra) ([]*store.JobItem, error) {
	seconds := extra.Seconds
	known := false
	for _, a := range BulkActions {
		known = known || a == action
	}
	if !known {
		return nil, Err("invalid_input")
	}
	chosen = sortedUnique(chosen)
	if action == "time" && (seconds < 3600 || seconds > MaxSeconds) {
		return nil, Err("invalid_expiry")
	}
	if action == "data" && (extra.Bytes <= 0 || extra.Bytes > 1_000_000*store.GB) {
		return nil, Err("invalid_volume")
	}
	single := s.Remote().SingleInbound()
	if action == "add" || action == "remove" || action == "move" {
		if len(chosen) == 0 {
			return nil, Err("no_inbound")
		}
		for _, id := range chosen {
			if s.Live.Inbound(id) == nil {
				return nil, Err("no_inbound")
			}
		}
		if action == "move" && len(s.protocolsOf(chosen)) != 1 {
			return nil, Err("mixed_protocols")
		}
		if action == "move" && len(chosen) > 1 && single {
			return nil, Err("single_inbound")
		}
	}
	var plan []*store.JobItem
	var err error
	s.Store.Read(func(d *store.Data) {
		actor := d.User(who.ID)
		if actor == nil {
			err = ErrStatus("forbidden", 403)
			return
		}
		seen := map[int64]bool{}
		for _, cid := range ids {
			if seen[cid] {
				continue
			}
			seen[cid] = true
			c := d.Customer(cid)
			if c == nil || (!actor.IsAdmin() && c.OwnerID != actor.ID) {
				continue
			}
			owner := d.User(c.OwnerID)
			rec := s.Live.Client(c.Email)
			item := &store.JobItem{CustomerID: cid, Email: c.Email, State: "waiting"}
			if rec != nil {
				item.Before = sortedUnique(rec.InboundIDs)
			}
			item.After = item.Before
			if owner != nil {
				item.Owner = owner.Username
			}
			plan = append(plan, item)
			switch action {
			case "time":
				item.AddSeconds = seconds
			case "data":
				item.AddBytes = extra.Bytes
			}
			if item.Reason = s.bulkSkip(c, rec, owner, action, chosen, single, item); item.Reason != "" {
				item.State = "skipped"
			}
		}
	})
	return plan, err
}

func (s *Service) bulkSkip(c *store.Customer, rec *xui.Record, owner *store.User, action string, chosen []int, single bool, item *store.JobItem) string {
	switch {
	case rec == nil:
		return "bulk_missing"
	case owner == nil || owner.Suspended || c.ForcedOff:
		return "bulk_owner_suspended"
	case !owner.IsAdmin() && !owner.Plan.Active(s.now()):
		return "bulk_plan_expired"
	}
	if action == "time" {
		if rec.Expiry == 0 {
			return "bulk_never_ends"
		}
		return ""
	}
	if action == "data" {
		if xui.Num(rec.Raw["totalGB"]) <= 0 {
			return "bulk_unlimited"
		}
		return ""
	}
	if action == "enable" || action == "disable" {
		on := action == "enable"
		item.Enable = &on
		if store.Bool(rec.Raw, "enable", true) == on {
			return "bulk_already"
		}
		return ""
	}
	current := item.Before
	protocols := s.protocolsOf(current)
	var after []int
	switch action {
	case "add":
		var usable []int
		for _, id := range chosen {
			if len(protocols) == 0 || protocols[s.Live.Inbound(id).Protocol] {
				usable = append(usable, id)
			}
		}
		if len(protocols) == 0 && len(s.protocolsOf(usable)) > 1 {
			return "mixed_protocols"
		}
		if len(usable) == 0 {
			return "bulk_different_protocol"
		}
		after = sortedUnique(append(append([]int{}, current...), usable...))
	case "remove":
		for _, id := range current {
			if !hasInt(chosen, id) {
				after = append(after, id)
			}
		}
		if sameSet(after, current) {
			return "bulk_not_on_inbound"
		}
		if len(after) == 0 {
			return "bulk_last_inbound"
		}
	case "move":
		if len(protocols) > 0 && !protocols[s.Live.Inbound(chosen[0]).Protocol] {
			return "bulk_different_protocol"
		}
		after = chosen
	}
	if sameSet(after, current) {
		return "bulk_already"
	}
	if len(after) > 1 && single {
		return "single_inbound"
	}
	for _, id := range after {
		if hasInt(current, id) {
			continue
		}
		if ib := s.Live.Inbound(id); ib == nil || !ib.Enabled {
			return "inbound_unavailable"
		}
		if !owner.IsAdmin() && !hasInt(owner.Inbounds, id) {
			return "bulk_inbound_denied"
		}
	}
	item.After = sortedUnique(after)
	return ""
}

// StartBulk saves a bulk job and runs it in the background. It returns the job ID.
func (s *Service) StartBulk(who Who, action string, plan []*store.JobItem, summary string) (string, error) {
	changes := 0
	for _, it := range plan {
		if it.State == "waiting" {
			changes++
		}
	}
	if changes == 0 {
		return "", Err("bulk_nothing")
	}
	id := xui.RandomToken(12)
	err := s.Store.Update(func(d *store.Data) error {
		actor, err := actorOK(d, who.ID)
		if err != nil {
			return err
		}
		d.Jobs = append(d.Jobs, &store.Job{ID: id, ActorID: actor.ID, Kind: action, Summary: summary, Status: "running", Items: plan, Created: s.now(), Updated: s.now()})
		s.record(d, &who, logged{Kind: "bulk_start", OwnerID: ownerOf(actor),
			Text: fmt.Sprintf("started a bulk change: **%s** for %d customers", summary, changes)})
		return nil
	})
	if err != nil {
		return "", err
	}
	go s.runBulk(who, id)
	return id, nil
}

// runBulk applies a bulk job customer by customer; each one is a normal,
// logged edit.
func (s *Service) runBulk(who Who, id string) {
	var items []store.JobItem
	s.Store.Read(func(d *store.Data) {
		if j := d.Job(id); j != nil {
			for _, it := range j.Items {
				items = append(items, *it)
			}
		}
	})
	for i, it := range items {
		if it.State != "waiting" {
			continue
		}
		var err error
		switch {
		case it.AddSeconds > 0:
			err = s.AddTime(who, it.CustomerID, it.AddSeconds)
		case it.AddBytes > 0:
			err = s.AddData(who, it.CustomerID, it.AddBytes)
		case it.Enable != nil:
			err = s.SetEnabled(who, it.CustomerID, *it.Enable)
		default:
			err = s.SetInbounds(who, it.CustomerID, it.After)
		}
		state, reason := "done", ""
		if err != nil {
			state, reason = "failed", Code(err)
			if m := xui.Message(err); m != "" {
				reason = m
			}
		}
		s.Store.UpdateLater(func(d *store.Data) {
			if j := d.Job(id); j != nil && i < len(j.Items) {
				j.Items[i].State, j.Items[i].Reason = state, reason
				j.Updated = s.now()
			}
		})
	}
	s.Store.Update(func(d *store.Data) error {
		j := d.Job(id)
		if j == nil {
			return nil
		}
		j.Status, j.Updated = "finished", s.now()
		actor := d.User(j.ActorID)
		s.record(d, &who, logged{Kind: "bulk_done", OwnerID: ownerOf(actor),
			Text: fmt.Sprintf("finished a bulk change: **%s** — %d changed, %d skipped, %d failed", j.Summary, j.Count("done"), j.Count("skipped"), j.Count("failed"))})
		return nil
	})
}

// InterruptJobs marks jobs cut off by a restart; their remaining customers were not changed.
func (s *Service) InterruptJobs() {
	s.Store.Update(func(d *store.Data) error {
		for _, j := range d.Jobs {
			if j.Status != "running" {
				continue
			}
			for _, it := range j.Items {
				if it.State == "waiting" {
					it.State, it.Reason = "skipped", "bulk_interrupted"
				}
			}
			j.Status = "interrupted"
		}
		return nil
	})
}
