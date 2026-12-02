//go:build windows && !x11

package main

import "github.com/gen2brain/iv"

func init() { d3dDevice = iv.D3D11Device }
