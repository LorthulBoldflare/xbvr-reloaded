package main

import (
	"context"

	"github.com/xbapps/xbvr/pkg/server"
)

var version = "CURRENT"
var commit = "HEAD"
var branch = "master"
var date = "moment ago"

func main() {
	server.StartServer(context.Background(), version, commit, branch, date)
}
