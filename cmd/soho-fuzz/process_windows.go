package main

import "os/exec"

// ownGroup leaves cmd as it is: on Windows only the direct child is stopped.
func ownGroup(*exec.Cmd) {}
