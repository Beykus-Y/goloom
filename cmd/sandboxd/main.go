// sandboxd runs as a VPS operator under the same rootless Docker user, not in
// the network-facing GoLoom container. Start only after configuring its socket.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Beykus-Y/goloom/internal/sandbox"
)

func main() {
	if err := serve(); err != nil {
		log.Fatal(err)
	}
}
func serve() error {
	socket := os.Getenv("GOLOOM_SANDBOX_SOCKET")
	token := os.Getenv("GOLOOM_SANDBOX_TOKEN")
	if !filepath.IsAbs(socket) {
		return errors.New("set the broker socket path inside a private directory")
	}
	parent := filepath.Dir(socket)
	real, err := filepath.EvalSymlinks(parent)
	if err != nil || real != parent {
		return errors.New("broker socket directory cannot contain symlinks")
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0002 != 0 {
		return errors.New("broker socket directory must not be world-writable")
	}
	lock, err := reserveSocket(socket)
	if err != nil {
		return err
	}
	defer lock.Close()
	setup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runner, err := sandbox.NewDocker(setup, os.Getenv("GOLOOM_ROOTLESS_DOCKER_SOCKET"), os.Getenv("GOLOOM_SANDBOX_IMAGE_ID"))
	if err != nil {
		return err
	}
	// Never advertise a stale tag/missing image, incompatible worker or unusable
	// rootless runtime. Only a fixed synthetic script runs; no chat files or tokens.
	if err := sandbox.SmokeBash(setup, runner); err != nil {
		return err
	}
	cancel()
	broker, err := sandbox.New(os.Getenv("GOLOOM_WORKSPACES_DIR"), token, runner)
	if err != nil {
		return err
	}
	defer broker.Close()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0660); err != nil {
		return err
	}
	srv := &http.Server{Handler: broker, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 80 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	stop, done := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer done()
	go func() {
		<-stop.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}()
	log.Print("GoLoom broker ready (local Unix socket; offline containers)")
	if err = srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
