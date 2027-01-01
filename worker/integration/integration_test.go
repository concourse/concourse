//go:build linux

package integration_test

import (
	"crypto/rand"
	"crypto/rsa"
	"os"
	"path/filepath"
	"syscall"

	"github.com/concourse/concourse/v8/flag"
	"github.com/concourse/concourse/v8/worker/workercmd"
	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/suite"
)

type WorkerRunnerSuite struct {
	suite.Suite
	wrkcmd workercmd.WorkerCommand
}

func (s *WorkerRunnerSuite) SetupTest() {
	s.wrkcmd = workercmd.WorkerCommand{}

	parser := flags.NewParser(&s.wrkcmd, flags.HelpFlag|flags.PassDoubleDash)
	parser.NamespaceDelimiter = "-"

	parser.FindOptionByLongName("baggageclaim-volumes").Required = false
	parser.FindOptionByLongName("tsa-worker-private-key").Required = false

	workDir := filepath.Join(s.T().TempDir(), "somedir")
	_, err := parser.ParseArgs([]string{"--work-dir", workDir, "--runtime", "containerd"})
	s.Require().NoError(err)

	signingKey, err := rsa.GenerateKey(rand.Reader, 2048)
	s.Require().NoError(err)

	s.wrkcmd.TSA.WorkerPrivateKey = &flag.PrivateKey{RSA: signingKey}
}

func (s *WorkerRunnerSuite) TestWorkDirIsCreated() {
	_, err := s.wrkcmd.Runner([]string{})
	s.Require().NoError(err)

	fileInfo, err := os.Stat(s.wrkcmd.WorkDir.Path())
	s.Require().NoError(err)
	s.True(fileInfo.IsDir())
	s.Equal(os.FileMode(0755), fileInfo.Mode().Perm())
}

func (s *WorkerRunnerSuite) TestRunnerRejectsFileAsWorkDir() {
	s.Require().NoError(os.WriteFile(s.wrkcmd.WorkDir.Path(), nil, 0600))

	_, err := s.wrkcmd.Runner([]string{})
	s.ErrorIs(err, syscall.ENOTDIR)
}
