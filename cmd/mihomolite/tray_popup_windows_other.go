//go:build windows && !amd64

package main

func startTrayPopup(_ *Application, _ uintptr) func() { return func() {} }
func trayToggleCard(_ trayPoint) bool                 { return false }
func trayHideCardForMenu()                            {}
