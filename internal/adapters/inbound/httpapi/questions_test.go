package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestAsyncChatEndpoints(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
	store := memorychat.New()
	builder := &handlerContextBuilder{}
	service, err := chat.NewService(store, builder, llmmock.New(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(authService)
	MountChat(router, service, authService)

	response := performRequest(router, http.MethodPost, "/v1/meetings/11/questions", `{"question":"question"}`, "valid-token")
	if response.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", response.Code, response.Body.String())
	}
	var created chatResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.RequestID == "" || created.Status != domain.ChatQueued || created.Answer != "" {
		t.Errorf("submit response = %+v", created)
	}
	path := "/v1/chat-requests/" + string(created.RequestID)
	if response := performRequest(router, http.MethodGet, path, "", ""); response.Code != http.StatusUnauthorized {
		t.Errorf("unauthorized status = %d", response.Code)
	}
	if response := performRequest(router, http.MethodGet, path, "", "valid-token"); response.Code != http.StatusOK {
		t.Errorf("polling status = %d, body = %s", response.Code, response.Body.String())
	}
	if response := performRequest(router, http.MethodPost, path+"/ack", "", "valid-token"); response.Code != http.StatusConflict {
		t.Errorf("early ack status = %d, body = %s", response.Code, response.Body.String())
	}
	if _, err := store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(context.Background(), created.RequestID, "safe answer"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		response := performRequest(router, http.MethodGet, path, "", "valid-token")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"answer":"safe answer"`) {
			t.Errorf("completed polling = %d, %s", response.Code, response.Body.String())
		}
	}
	if response := performRequest(router, http.MethodPost, path+"/ack", "", "valid-token"); response.Code != http.StatusNoContent {
		t.Errorf("ack status = %d, body = %s", response.Code, response.Body.String())
	}
	if response := performRequest(router, http.MethodGet, path, "", "valid-token"); response.Code != http.StatusNotFound {
		t.Errorf("polling after ack status = %d", response.Code)
	}
}

func TestChatEndpointValidationAndResourceHiding(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
	store := memorychat.New()
	builder := &handlerContextBuilder{}
	service, err := chat.NewService(store, builder, llmmock.New(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(authService)
	MountChat(router, service, authService)
	if response := performRequest(router, http.MethodPost, "/v1/meetings/11/questions", `{"question":""}`, "valid-token"); response.Code != http.StatusBadRequest {
		t.Errorf("empty question status = %d", response.Code)
	}
	builder.err = domain.ErrMaterialNotReady
	if response := performRequest(router, http.MethodPost, "/v1/meetings/11/questions", `{"question":"question"}`, "valid-token"); response.Code != http.StatusConflict {
		t.Errorf("not ready status = %d", response.Code)
	}
	builder.err = domain.ErrMeetingNotFound
	if response := performRequest(router, http.MethodPost, "/v1/meetings/11/questions", `{"question":"question"}`, "valid-token"); response.Code != http.StatusNotFound {
		t.Errorf("foreign meeting status = %d", response.Code)
	}
	foreign := domain.NewChatRequest(8, 11, "secret question", time.Now())
	if err := store.Create(context.Background(), foreign); err != nil {
		t.Fatal(err)
	}
	foreignResponse := performRequest(router, http.MethodGet, "/v1/chat-requests/"+string(foreign.ID), "", "valid-token")
	unknownResponse := performRequest(router, http.MethodGet, "/v1/chat-requests/unknown", "", "valid-token")
	if foreignResponse.Code != http.StatusNotFound || unknownResponse.Code != http.StatusNotFound || foreignResponse.Body.String() != unknownResponse.Body.String() {
		t.Errorf("resource hiding differs: %d %q and %d %q", foreignResponse.Code, foreignResponse.Body.String(), unknownResponse.Code, unknownResponse.Body.String())
	}
	if strings.Contains(foreignResponse.Body.String(), "secret") {
		t.Error("foreign request data leaked")
	}
}

type handlerContextBuilder struct {
	err error
}

func (b *handlerContextBuilder) BuildContext(context.Context, int64, int64, string) (string, error) {
	return "context", b.err
}
