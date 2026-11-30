//go:build darwin && !x11

#include "textflag.h"

TEXT thunk<>(SB),NOSPLIT|NOFRAME,$0-0
	PUSHQ	BP
	MOVQ	SP, BP
	PUSHQ	BX
	SUBQ	$72, SP
	MOVQ	DI, BX

	MOVQ	136(BX), CX
	LEAQ	144(BX), SI
	MOVQ	SP, DI
copy:
	TESTQ	CX, CX
	JZ	regs
	MOVQ	0(SI), AX
	MOVQ	AX, 0(DI)
	ADDQ	$8, SI
	ADDQ	$8, DI
	DECQ	CX
	JMP	copy

regs:
	MOVSD	72(BX), X0
	MOVSD	80(BX), X1
	MOVSD	88(BX), X2
	MOVSD	96(BX), X3
	MOVSD	104(BX), X4
	MOVSD	112(BX), X5
	MOVSD	120(BX), X6
	MOVSD	128(BX), X7
	MOVQ	8(BX), DI
	MOVQ	16(BX), SI
	MOVQ	24(BX), DX
	MOVQ	32(BX), CX
	MOVQ	40(BX), R8
	MOVQ	48(BX), R9
	MOVQ	0(BX), R10
	MOVL	$8, AX
	CALL	R10

	MOVQ	AX, 208(BX)
	MOVQ	DX, 216(BX)
	MOVSD	X0, 224(BX)
	MOVSD	X1, 232(BX)

	ADDQ	$72, SP
	POPQ	BX
	POPQ	BP
	RET

GLOBL ·fnthunk(SB), RODATA, $8
DATA ·fnthunk(SB)/8, $thunk<>(SB)

TEXT blocksig<>(SB),NOSPLIT|NOFRAME,$0-0
	PUSHQ	BX
	SUBQ	$16, SP
	MOVQ	DI, BX
	CALL	iv_pthread_self(SB)
	CMPQ	AX, 40(BX)
	JEQ	blocked
	MOVQ	AX, 40(BX)
	MOVL	$0xFFFFFFFF, 0(SP)
	MOVL	$1, DI
	MOVQ	SP, SI
	XORL	DX, DX
	CALL	iv_pthread_sigmask(SB)
blocked:
	ADDQ	$16, SP
	POPQ	BX
	RET

TEXT displayLink<>(SB),NOSPLIT|NOFRAME,$0-0
	PUSHQ	BP
	MOVQ	SP, BP
	PUSHQ	BX
	PUSHQ	R12
	MOVQ	R9, BX
	MOVQ	BX, DI
	CALL	blocksig<>(SB)

	LOCK
	INCQ	0(BX)
	MOVL	12(BX), AX
	TESTL	AX, AX
	JZ	done

	CALL	iv_objc_autoreleasePoolPush(SB)
	MOVQ	AX, R12
	MOVQ	16(BX), DI
	MOVQ	24(BX), SI
	MOVQ	32(BX), DX
	XORL	CX, CX
	CALL	iv_objc_msgSend(SB)
	MOVQ	R12, DI
	CALL	iv_objc_autoreleasePoolPop(SB)

done:
	XORL	AX, AX
	POPQ	R12
	POPQ	BX
	POPQ	BP
	RET

GLOBL ·fndisplayLink(SB), RODATA, $8
DATA ·fndisplayLink(SB)/8, $displayLink<>(SB)

TEXT willClose<>(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	·stateOffset(SB), AX
	MOVQ	0(DI)(AX*1), AX
	TESTQ	AX, AX
	JZ	done
	LOCK
	ORL	$1, 8(AX)
done:
	RET

GLOBL ·fnwillClose(SB), RODATA, $8
DATA ·fnwillClose(SB)/8, $willClose<>(SB)

TEXT didResize<>(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	·stateOffset(SB), AX
	MOVQ	0(DI)(AX*1), AX
	TESTQ	AX, AX
	JZ	done
	LOCK
	ORL	$2, 8(AX)
done:
	RET

GLOBL ·fndidResize(SB), RODATA, $8
DATA ·fndidResize(SB)/8, $didResize<>(SB)
