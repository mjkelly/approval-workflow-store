package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/spf13/pflag"
)

var (
	addrFlag   *string = pflag.String("addr", "127.0.0.1:8200", "address to bind to")
	dataDir    *string = pflag.String("data-dir", "./data", "directory to store data we serve")
	requestDir *string = pflag.String("request-dir", "./requests", "directory to store request state")
)

func usage() {
	pflag.PrintDefaults()
}

type Server struct {
	// Add fields for server configuration, such as address and data directory
	Address    string
	RequestDir string
	DataDir    string

	// For communicating approvals to waiting handlers
	// responses    map[string]Response
	// responsesMux sync.Mutex

	responses sync.Map
}

type Request struct {
	// UUID is the identifier the server assigns to the request.
	UUID string `json:"uuid"`
	// When the server received the request
	Time string `json:"time"`
	// Client who made the request
	ClientIP string `json:"client-ip"`
	// User-provided: ID of the resource requested.
	ID string `json:"id"`
	// User-provided: hostname of the requester.
	Hostname string `json:"hostname"`
	Comment  string `json:"comment"`
}

type Response struct {
	// Whether request is approved or denied (true = approve, false = deny)
	Approve bool `json:"approve"`
	// What request ID do we approve or deny?
	ReqUUID string `json:"id"`
	// Client who approved or denied
	ClientIP string `json:"client-ip"`
	// Approver-provided comment
	Comment string `json:"comment"`
}

// type CondMap struct {
// 	mu   sync.RWMutex
// 	data map[string]*sync.Cond
// }

// func (s *CondMap) Get(key string) (*sync.Cond, bool) {
// 	s.mu.RLock()
// 	defer s.mu.RUnlock()
// 	val, ok := s.data[key]
// 	return val, ok
// }

// func (s *CondMap) Set(key string, val *sync.Cond) {
// 	s.mu.Lock()
// 	defer s.mu.Unlock()
// 	s.data[key] = val
// }

func (s *Server) RequestHandler(c *gin.Context) {
	resp, err := s.SaveRequest(c)
	if err != nil {
		c.JSON(500, gin.H{
			"error": err.Error(),
		})
		return
	}
	// cond := sync.NewCond()
	done := make(chan bool)
	s.responses.Store(resp.UUID, done)
	// We only use `cond` as a notification mechanism, so we don't wait
	// on it in a loop.
	log.Printf("RequestHandler: waiting on %s", resp.UUID)
	_ = <-done
	log.Printf("RequestHandler: got %s!", resp.UUID)
	s.responses.Delete(resp.UUID)
	// c.JSON(200, gin.H{
	// 	"id":   resp.ID,
	// 	"uuid": resp.UUID,
	// })
	dataPath := path.Join(s.DataDir, resp.ID)
	data, err := os.ReadFile(dataPath)
	if err != nil {
		c.JSON(404, gin.H{
			"id":    resp.ID,
			"error": "not found",
		})
		return
	}
	c.JSON(200, gin.H{
		"id":   resp.ID,
		"data": string(data),
	})
}

func (s *Server) SaveRequest(c *gin.Context) (Request, error) {
	id := c.Param("id")
	hostname := c.Request.Header.Get("X-Hostname")
	comment := c.Request.Header.Get("X-Comment")
	data := Request{
		// From the server
		UUID:     uuid.NewString(),
		Time:     time.Now().Format(time.RFC3339),
		ClientIP: c.ClientIP(),
		// From the user
		ID:       id,
		Hostname: hostname,
		Comment:  comment,
	}
	path := path.Join(s.RequestDir, data.UUID)

	jsonData, err := json.Marshal(data)
	if err != nil {
		return Request{}, err
	}
	err = os.WriteFile(path, jsonData, 0600)
	if err != nil {
		return Request{}, err
	}

	return data, nil
}

func (s *Server) ApproveHandler(c *gin.Context) {
	id := c.Param("request")
	comment := c.Request.Header.Get("X-Comment")
	response := Response{
		Approve:  true,
		ReqUUID:  id,
		ClientIP: c.ClientIP(),
		Comment:  comment,
	}
	log.Printf("ApproveHandler: checking for value in %s", id)
	s.saveResponse(c, &response)
	if val, ok := s.responses.Load(id); ok {
		log.Printf("ApproveHandler: notifying %s - got %+v", id, val.(chan bool))
		val.(chan bool) <- true
		log.Printf("ApproveHandler: done notifying %s", id)
	}
}

func (s *Server) saveResponse(c *gin.Context, response *Response) {
	reqPath := path.Join(s.RequestDir, response.ReqUUID)

	reqStat, err := os.Stat(reqPath)
	if err != nil {
		c.JSON(403, gin.H{
			"id":    response.ReqUUID,
			"error": fmt.Errorf("cannot read request path: %w", err).Error(),
		})
		return
	}
	if !reqStat.Mode().IsRegular() {
		c.JSON(403, gin.H{
			"id":    response.ReqUUID,
			"error": "request file is not regular file",
		})
		return
	}
	responseData, err := json.Marshal(response)
	if err != nil {
		c.JSON(500, gin.H{
			"id":    response.ReqUUID,
			"error": fmt.Errorf("cannot marshal response data: %w", err).Error(),
		})
		return
	}

	// We can approve the request!
	respPath := path.Join(s.RequestDir, response.ReqUUID+".response")
	_, err = os.Stat(respPath)
	if err == nil {
		c.JSON(403, gin.H{
			"id":    response.ReqUUID,
			"error": "response already exists!",
		})
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		c.JSON(403, gin.H{
			"id":    response.ReqUUID,
			"error": fmt.Errorf("cannot stat response file: %w", err).Error(),
		})
		return
	}
	err = os.WriteFile(respPath, responseData, 0600)
	if err != nil {
		c.JSON(500, gin.H{
			"id":    response.ReqUUID,
			"error": err.Error(),
		})
		return
	}
	c.JSON(200, response)
}

func (s *Server) Run() error {
	err := os.MkdirAll(s.DataDir, 0700)
	if err != nil {
		return err
	}
	err = os.MkdirAll(s.RequestDir, 0700)
	if err != nil {
		return err
	}
	router := gin.Default()
	router.GET("/request/:id", s.RequestHandler)
	router.GET("/approve/:request", s.ApproveHandler)
	return router.Run(*addrFlag)
}

func main() {
	pflag.Usage = usage
	pflag.Parse()

	server := &Server{
		Address:    *addrFlag,
		DataDir:    *dataDir,
		RequestDir: *requestDir,
	}

	err := server.Run()
	if err != nil {
		log.Fatal(err)
	}
}
