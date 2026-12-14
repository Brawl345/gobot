package gpt

import (
	"testing"
	"time"

	"github.com/Brawl345/gobot/model"
	"github.com/PaulSonOfLars/gotgbot/v2"
)

type fakeGPTService struct {
	responseID string
}

func (f *fakeGPTService) GetResponseID(*gotgbot.Chat) (model.GPTData, error) {
	return model.GPTData{}, nil
}

func (f *fakeGPTService) ResetResponseID(*gotgbot.Chat) error {
	f.responseID = ""
	return nil
}

func (f *fakeGPTService) SetResponseID(_ *gotgbot.Chat, responseID string) error {
	f.responseID = responseID
	return nil
}

func TestConversationLockSerializesRequestsPerChat(t *testing.T) {
	p := New(nil, nil, &fakeGPTService{})
	chat := &gotgbot.Chat{Id: 1}

	unlock := p.lockConversation(chat)

	otherDone := make(chan struct{})
	go func() {
		p.lockConversation(&gotgbot.Chat{Id: 2})()
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(time.Second):
		t.Fatal("request in another chat waited for the lock")
	}

	acquired := make(chan struct{})
	go func() {
		p.lockConversation(chat)()
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("second request in the same chat did not wait")
	case <-time.After(50 * time.Millisecond):
	}

	unlock()
	unlock()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second request never got the lock")
	}
}

func TestResetDiscardsResponseOfRunningRequest(t *testing.T) {
	service := &fakeGPTService{}
	p := New(nil, nil, service)
	chat := &gotgbot.Chat{Id: 1}
	other := &gotgbot.Chat{Id: 2}

	running := p.resetCount(chat)
	otherRunning := p.resetCount(other)
	if err := p.resetConversation(chat); err != nil {
		t.Fatal(err)
	}

	if err := p.saveResponseID(chat, "stale", running); err != nil {
		t.Fatal(err)
	}
	if service.responseID != "" {
		t.Fatalf("stale response ID %q was saved after reset", service.responseID)
	}

	if err := p.saveResponseID(other, "other", otherRunning); err != nil {
		t.Fatal(err)
	}
	if service.responseID != "other" {
		t.Fatalf("response ID of another chat was discarded")
	}

	if err := p.saveResponseID(chat, "fresh", p.resetCount(chat)); err != nil {
		t.Fatal(err)
	}
	if service.responseID != "fresh" {
		t.Fatalf("response ID of a request started after the reset was discarded")
	}
}
