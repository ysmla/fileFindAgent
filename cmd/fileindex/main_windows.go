// fileindex runs under SCM as LocalSystem. Configuration is fixed by the
// installer, e.g. fileindex -instance papers -sid S-1-... D:\Papers.
package main

import (
	"context"
	"filefindagent/internal/ntfs"
	"flag"
	"golang.org/x/sys/windows/svc"
	"os"
)

type service struct {
	instance, sid string
	roots         []string
}

func (s service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	status <- svc.Status{State: svc.StartPending}
	go func() { done <- ntfs.Run(ctx, s.instance, s.sid, s.roots) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case e := <-done:
			if e != nil {
				return true, 1
			}
			return false, 0
		case r := <-requests:
			switch r.Cmd {
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			case svc.Interrogate:
				status <- r.CurrentStatus
			}
		}
	}
}
func main() {
	instance := flag.String("instance", "", "local instance")
	sid := flag.String("sid", "", "allowed user SID")
	flag.Parse()
	if svc.Run("FileFindAgent-"+*instance, service{*instance, *sid, flag.Args()}) != nil {
		os.Exit(1)
	}
}
