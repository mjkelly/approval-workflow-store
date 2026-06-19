package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"github.com/google/uuid"
	"github.com/spf13/pflag"
)

var (
	addrFlag       *string = pflag.String("addr", "127.0.0.1:8200", "address to bind to")
	dataDir        *string = pflag.String("data-dir", "./data", "directory to store data we serve")
	requestDir     *string = pflag.String("request-dir", "./requests", "directory to store request state")
	reviewLinkBase *string = pflag.String("review-link-base", "http://localhost:8200", "this is the base URL for approve links we send to admins")
	hookCmd        *string = pflag.String("request-hook", "", "If set, we run this command with a single text arg when we get an approval request; not a command line, just a command name")
)

// We trim user-provided headers to this length before writing them
const MAX_HEADER_LEN = 256

func usage() {
	pflag.PrintDefaults()
}

type Server struct {
	// Add fields for server configuration, such as address and data directory
	Address    string
	RequestDir string
	DataDir    string

	// For communicating approvals to waiting handlers
	responses sync.Map

	reviewTmpl     *template.Template
	postReviewTmpl *template.Template
	reviewErrTmpl  *template.Template
}

type Request struct {
	// UUID is the identifier the server assigns to the request. We send this back to the client.
	UUID string `json:"uuid"`
	// When the server received the request
	Time string `json:"time"`
	// Client who made the request
	ClientIP string `json:"client-ip"`
	// User-provided: path of the resource requested. This corresponds to a path on disk.
	Path string `json:"path"`
	// User-provided: hostname of the requester.
	Hostname string `json:"hostname"`
	Comment  string `json:"comment"`

	// Any approval must include this token. It is never sent to the client.
	ApprovalToken string
}

func (r *Request) ReviewLink() string {
	return fmt.Sprintf("%s/review/%s?token=%s", *reviewLinkBase, r.UUID, r.ApprovalToken)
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

const REVIEW_TMPL_NAME = "review.html"
const REVIEW_TMPL = `<html>
  <head>
    <title>Review Request for {{ .Request.Path }}</title>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width,initial-scale=1">
  </head>
  <body >
    <h1>Review Request for {{ .Request.Path }}</h1>
    <p>
		<b>Requested resource path:</b> {{ .Request.Path }}<br>
		<b>Request Time:</b> {{ .Request.Time }}<br>
		<b>Comment:</b> {{ .Request.Comment }}<br>
		<b>From IP:</b> {{ .Request.ClientIP }}<br>
		<b>From Hostname (client provided):</b> {{ .Request.Hostname }}<br>
		<b>Request UUID:</b> {{ .Request.UUID }}<br>
	</p>
	<form method="POST" action="/review/{{ .Request.UUID }}">
		<input type="hidden" name="display" value="html">
		<input type="hidden" name="token" value="{{ .Token }}">
		<button type="submit" name="action" value="approve">Approve</button>
		<button type="submit" name="action" value="deny">Deny</button>
	</form>
  </body>
</html>
`

const POST_REVIEW_TMPL_NAME = "post_review.html"
const POST_REVIEW_TMPL = `<html>
  <head>
    <title>Review Done for {{ .UUID }}</title>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width,initial-scale=1">
  </head>
  <body >
    <h1>Review Done for {{ .UUID }}</h1>
	<p>Your response: <b>{{ .Action }}</b></p>
	<p>You can close this window.</p>
  </body>
</html>
`

const REVIEW_ERR_TMPL_NAME = "review_err.html"
const REVIEW_ERR_TMPL = `<html>
  <head>
    <title>Error reviewing {{ .UUID }}</title>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width,initial-scale=1">
  </head>
  <body >
    <h1>Error reviewing {{ .UUID }}</h1>
	<p style="color: red;">Error: {{ .Error }}</p>
  </body>
</html>
`

func (s *Server) RequestHandler(c *gin.Context) {
	request, err := s.SaveRequest(c)
	if err != nil {
		c.JSON(500, gin.H{
			"error": err.Error(),
		})
		return
	}
	done := make(chan bool)
	s.responses.Store(request.UUID, done)
	log.Printf("RequestHandler: waiting on %s", request.UUID)
	log.Printf("Review link: %s", request.ReviewLink())
	// This is not fatal if it fails
	if err = s.runRequestHook(&request); err != nil {
		log.Printf("Error running review hook: %s", err.Error())
	}
	approved := <-done
	log.Printf("RequestHandler: got %s, approved=%v", request.UUID, approved)
	s.responses.Delete(request.UUID)

	if approved {
		dataPath := path.Join(s.DataDir, request.Path)
		data, err := os.ReadFile(dataPath)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{
				"uuid":  request.UUID,
				"path":  request.Path,
				"error": "not found",
			})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"uuid": request.UUID,
			"path": request.Path,
			"data": string(data),
		})
	} else {
		c.JSON(http.StatusForbidden, gin.H{
			"uuid":  request.UUID,
			"path":  request.Path,
			"error": "access denied",
		})
	}
}

func (s *Server) SaveRequest(c *gin.Context) (Request, error) {
	path_ := c.Param("path")
	hostname := c.Request.Header.Get("X-Hostname")
	hostname = hostname[:min(len(hostname), MAX_HEADER_LEN)]
	comment := c.Request.Header.Get("X-Comment")
	comment = comment[:min(len(comment), MAX_HEADER_LEN)]

	tokenBytes := make([]byte, 32)
	_, err := rand.Read(tokenBytes)
	if err != nil {
		return Request{}, err
	}
	token := base64.URLEncoding.EncodeToString(tokenBytes)

	data := Request{
		// From the server
		UUID:     uuid.NewString(),
		Time:     time.Now().Format(time.RFC3339),
		ClientIP: c.ClientIP(),
		// Any approval must include this string
		ApprovalToken: token,
		// From the user
		Path:     path_,
		Hostname: hostname,
		Comment:  comment,
	}
	fsPath := path.Join(s.RequestDir, data.UUID)

	jsonData, err := json.Marshal(data)
	if err != nil {
		return Request{}, err
	}
	err = os.WriteFile(fsPath, jsonData, 0600)
	if err != nil {
		return Request{}, err
	}
	return data, nil
}

func (s *Server) ApproveHandler(c *gin.Context) {
	uuid := c.Param("request")
	action := c.PostForm("action")
	display := c.PostForm("display")
	comment := c.PostForm("comment")
	clientToken := c.PostForm("token")
	response := Response{
		Approve:  action == "approve",
		ReqUUID:  uuid,
		ClientIP: c.ClientIP(),
		Comment:  comment,
	}
	log.Printf("ApproveHandler: action=%s for req UUID=%s", action, uuid)
	log.Printf("ApproveHandler: checking for value in %s", uuid)
	err := s.saveResponse(&response, clientToken)
	if err != nil {
		// Error either in HTML or JSON
		s.writeReviewError(c,
			display,
			http.StatusForbidden,
			gin.H{
				"UUID":  uuid,
				"Error": err.Error(),
			})
		return
	}
	if val, ok := s.responses.Load(uuid); ok {
		log.Printf("ApproveHandler: notifying %s - got %+v", uuid, val.(chan bool))
		val.(chan bool) <- response.Approve
		log.Printf("ApproveHandler: done notifying %s", uuid)
	}

	// Successful response, either in HTML or JSON.
	s.writePostReview(
		c,
		display,
		gin.H{
			"UUID":   uuid,
			"Action": action,
		},
	)
}

func (s *Server) writePostReview(c *gin.Context, display string, obj any) {
	code := http.StatusOK
	if display == "html" {
		c.Render(code,
			render.HTML{
				Template: s.postReviewTmpl,
				Name:     POST_REVIEW_TMPL_NAME,
				Data:     obj,
			})
	} else {
		c.JSON(code, obj)
	}
}

func (s *Server) writeReviewError(c *gin.Context, display string, code int, obj any) {
	if display == "html" {
		c.Render(code,
			render.HTML{
				Template: s.reviewErrTmpl,
				Name:     REVIEW_ERR_TMPL_NAME,
				Data:     obj,
			})
	} else {
		c.JSON(code, obj)
	}
}

func (s *Server) loadRequest(reqUUID string) (*Request, error) {
	reqPath := path.Join(s.RequestDir, reqUUID)

	data, err := os.ReadFile(reqPath)
	if err != nil {
		return nil, err
	}
	request := Request{}
	err = json.Unmarshal(data, &request)
	if err != nil {
		return nil, err
	}
	return &request, nil
}

func (s *Server) saveResponse(response *Response, token string) error {
	// try to load the request to make sure it exists and is valid
	request, err := s.loadRequest(response.ReqUUID)
	if err != nil {
		return err
	}

	if request.ApprovalToken != token {
		return fmt.Errorf("token for request %s is missing or invalid", request.UUID)
	}

	responseData, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("cannot marshal response data: %w", err)
	}

	// We can approve the request!
	respPath := path.Join(s.RequestDir, response.ReqUUID+".response")
	_, err = os.Stat(respPath)
	if err == nil {
		return fmt.Errorf("response for %s already exists!", response.ReqUUID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot stat response file: %w", err)
	}
	err = os.WriteFile(respPath, responseData, 0600)
	if err != nil {
		return err
	}
	return nil
}

func (s *Server) runRequestHook(request *Request) error {
	if *hookCmd == "" {
		return nil
	}
	arg := fmt.Sprintf("Request ID %s for %s from %s: %s",
		request.UUID,
		request.Path,
		request.ClientIP,
		request.ReviewLink())
	log.Printf("Running hook command: %s %s", *hookCmd, arg)
	cmd := exec.Command(*hookCmd, arg)
	if err := cmd.Run(); err != nil {
		return err
	}
	return nil
}

func (s *Server) ReviewHTMLHandler(c *gin.Context) {
	reqUUID := c.Param("request")
	token := c.DefaultQuery("token", "")
	request, err := s.loadRequest(reqUUID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"id":    reqUUID,
			"error": err.Error(),
		})
		return
	}

	// This is a convenience for the user. We check this again when we go to write the approval.
	if request.ApprovalToken != token {
		s.writeReviewError(c,
			"html",
			http.StatusForbidden,
			gin.H{
				"UUID":  reqUUID,
				"Error": errors.New("token is missing or invalid"),
			})
		return
	}

	log.Printf("ReviewHTMLHandler: request UUID %s = %+v", reqUUID, *request)
	c.Render(
		http.StatusOK,
		render.HTML{
			Template: s.reviewTmpl,
			Name:     REVIEW_TMPL_NAME,
			Data: gin.H{
				"Request": *request,
				"Token":   token,
			},
		},
	)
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

	s.reviewTmpl = template.Must(template.New(REVIEW_TMPL_NAME).Parse(REVIEW_TMPL))
	s.postReviewTmpl = template.Must(template.New(POST_REVIEW_TMPL_NAME).Parse(POST_REVIEW_TMPL))
	s.reviewErrTmpl = template.Must(template.New(REVIEW_ERR_TMPL_NAME).Parse(REVIEW_ERR_TMPL))

	router := gin.Default()
	router.GET("/request/:path", s.RequestHandler)
	router.POST("/review/:request", s.ApproveHandler)
	router.GET("/review/:request", s.ReviewHTMLHandler)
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
