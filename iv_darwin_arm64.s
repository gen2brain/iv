//go:build darwin && !x11

#include "textflag.h"

TEXT thunk<>(SB),NOSPLIT|NOFRAME,$0-0
	SUB	$96, RSP
	STP	(R29, R30), 64(RSP)
	ADD	$64, RSP, R29
	MOVD	R19, 80(RSP)
	MOVD	R0, R19

	MOVD	136(R19), R9
	ADD	$144, R19, R10
	MOVD	RSP, R11
copy:
	CBZ	R9, regs
	MOVD.P	8(R10), R12
	MOVD.P	R12, 8(R11)
	SUB	$1, R9
	B	copy

regs:
	FMOVD	72(R19), F0
	FMOVD	80(R19), F1
	FMOVD	88(R19), F2
	FMOVD	96(R19), F3
	FMOVD	104(R19), F4
	FMOVD	112(R19), F5
	FMOVD	120(R19), F6
	FMOVD	128(R19), F7
	MOVD	16(R19), R1
	MOVD	24(R19), R2
	MOVD	32(R19), R3
	MOVD	40(R19), R4
	MOVD	48(R19), R5
	MOVD	56(R19), R6
	MOVD	64(R19), R7
	MOVD	8(R19), R0
	MOVD	0(R19), R16
	BL	(R16)

	MOVD	R0, 208(R19)
	MOVD	R1, 216(R19)
	FMOVD	F0, 224(R19)
	FMOVD	F1, 232(R19)
	FMOVD	F2, 240(R19)
	FMOVD	F3, 248(R19)

	MOVD	80(RSP), R19
	LDP	64(RSP), (R29, R30)
	ADD	$96, RSP
	RET

GLOBL ·fnthunk(SB), RODATA, $8
DATA ·fnthunk(SB)/8, $thunk<>(SB)

TEXT blocksig<>(SB),NOSPLIT|NOFRAME,$0-0
	SUB	$32, RSP
	STP	(R29, R30), 0(RSP)
	MOVD	RSP, R29
	MOVD	R19, 16(RSP)
	MOVD	R0, R19
	BL	iv_pthread_self(SB)
	MOVD	40(R19), R1
	CMP	R0, R1
	BEQ	blocked
	MOVD	R0, 40(R19)
	MOVW	$0xFFFFFFFF, R1
	MOVW	R1, 24(RSP)
	MOVD	$1, R0
	ADD	$24, RSP, R1
	MOVD	ZR, R2
	BL	iv_pthread_sigmask(SB)
blocked:
	MOVD	16(RSP), R19
	LDP	0(RSP), (R29, R30)
	ADD	$32, RSP
	RET

TEXT displayLink<>(SB),NOSPLIT|NOFRAME,$0-0
	SUB	$32, RSP
	STP	(R29, R30), 0(RSP)
	MOVD	RSP, R29
	STP	(R19, R20), 16(RSP)
	MOVD	R5, R19
	MOVD	R19, R0
	BL	blocksig<>(SB)

	MOVD	$1, R9
	LDADDALD	R9, (R19), ZR
	ADD	$12, R19, R8
	LDARW	(R8), R9
	CBZW	R9, done

	BL	iv_objc_autoreleasePoolPush(SB)
	MOVD	R0, R20
	MOVD	16(R19), R0
	MOVD	24(R19), R1
	MOVD	32(R19), R2
	MOVD	ZR, R3
	BL	iv_objc_msgSend(SB)
	MOVD	R20, R0
	BL	iv_objc_autoreleasePoolPop(SB)

done:
	MOVW	ZR, R0
	LDP	16(RSP), (R19, R20)
	LDP	0(RSP), (R29, R30)
	ADD	$32, RSP
	RET

GLOBL ·fndisplayLink(SB), RODATA, $8
DATA ·fndisplayLink(SB)/8, $displayLink<>(SB)

TEXT willClose<>(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	·stateOffset(SB), R9
	MOVD	(R0)(R9), R10
	CBZ	R10, done
	ADD	$8, R10
	MOVW	$1, R11
	LDORALW	R11, (R10), ZR
done:
	RET

GLOBL ·fnwillClose(SB), RODATA, $8
DATA ·fnwillClose(SB)/8, $willClose<>(SB)

TEXT didResize<>(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	·stateOffset(SB), R9
	MOVD	(R0)(R9), R10
	CBZ	R10, done
	ADD	$8, R10
	MOVW	$2, R11
	LDORALW	R11, (R10), ZR
done:
	RET

GLOBL ·fndidResize(SB), RODATA, $8
DATA ·fndidResize(SB)/8, $didResize<>(SB)
