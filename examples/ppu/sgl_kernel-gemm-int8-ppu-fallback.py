from typing import Optional

import torch


def gptq_dequantize(
    qweight: torch.Tensor,
    scales: torch.Tensor,
    qzeros: torch.Tensor,
) -> torch.Tensor:
    bits = 32 * qzeros.size(1) // qweight.size(1)
    if bits not in [2, 4, 8]:
        raise NotImplementedError("Only 2,4,8 bits are supported.")
    group_size = 32 * qweight.size(0) // qzeros.size(0) // bits

    wf = (
        torch.tensor(list(range(0, 32, bits)), dtype=torch.int32)
        .unsqueeze(0)
        .to(qweight.device)
    )

    zeros = torch.bitwise_right_shift(
        torch.unsqueeze(qzeros, 2).expand(-1, -1, 32 // bits), wf.unsqueeze(0)
    ).to(torch.int8)
    zeros = torch.bitwise_and(zeros, (2**bits) - 1)
    zeros = zeros + 1
    zeros = zeros.reshape(-1, 1, zeros.shape[1] * zeros.shape[2])

    scales = scales.reshape(-1, 1, scales.shape[-1])

    weight = torch.bitwise_right_shift(
        torch.unsqueeze(qweight, 1).expand(-1, 32 // bits, -1), wf.unsqueeze(-1)
    ).to(torch.int8)
    weight = torch.bitwise_and(weight, (2**bits) - 1)
    weight = weight.reshape(-1, group_size, weight.shape[2])
    weight = scales * (weight - zeros)
    weight = weight.reshape(weight.shape[0] * weight.shape[1], weight.shape[2])
    return weight


def int8_scaled_mm(mat_a, mat_b, scales_a, scales_b, out_dtype, bias=None):
    op = getattr(torch.ops.sgl_kernel, "int8_scaled_mm", None)
    if op is not None:
        return op.default(
            mat_a,
            mat_b,
            scales_a,
            scales_b,
            out_dtype,
            bias,
        )
    # PPU fallback: the trimmed sgl_kernel build for PPU ships no
    # int8_scaled_mm op. Emulate it with torch._int_mm (int8 GEMM via the
    # cublas-compatible layer, returns int32) plus fp32 scale epilogue.
    #   mat_a:   (m, k) int8, per-token symmetric quant
    #   scales_a: (m, 1) fp32
    #   mat_b:   (k, n) int8 (weights already transposed after loading)
    #   scales_b: (n, 1) fp32 per-channel, or a scalar (per-tensor)
    m = mat_a.size(0)
    if m > 16:
        y = torch._int_mm(mat_a, mat_b)
    else:
        # The PPU cublas int8 path requires M > 16. Pad rows and slice.
        pad_m = 32
        mat_a_p = mat_a.new_zeros((pad_m,) + tuple(mat_a.shape[1:]))
        mat_a_p[:m] = mat_a
        y = torch._int_mm(mat_a_p, mat_b)[:m]
    sb = scales_b
    while sb.dim() > 1:
        sb = sb.squeeze(-1)
    y = y.to(torch.float32) * scales_a * sb
    if bias is not None:
        y = y + bias
    return y.to(out_dtype)


def fp8_scaled_mm(mat_a, mat_b, scales_a, scales_b, out_dtype, bias=None):
    return torch.ops.sgl_kernel.fp8_scaled_mm.default(
        mat_a,
        mat_b,
        scales_a,
        scales_b,
        out_dtype,
        bias,
    )


def sgl_per_token_group_quant_8bit(
    input: torch.Tensor,
    output_q: torch.Tensor,
    output_s: torch.Tensor,
    group_size: int,
    eps: float,
    fp8_min: float,
    fp8_max: float,
    scale_ue8m0: bool = False,
    fuse_silu_and_mul: bool = False,
    masked_m: Optional[torch.Tensor] = None,
    enable_v2: Optional[bool] = None,
) -> None:
    _V2_KERNEL_SUPPORTED_GROUP_SIZES = [16, 32, 64, 128]
    if enable_v2 is None:
        enable_v2 = group_size in _V2_KERNEL_SUPPORTED_GROUP_SIZES

    if enable_v2:
        return torch.ops.sgl_kernel.sgl_per_token_group_quant_8bit_v2.default(
            input,
            output_q,
            output_s,
            group_size,
            eps,
            fp8_min,
            fp8_max,
            scale_ue8m0,
            fuse_silu_and_mul,
            masked_m,
        )

    assert not fuse_silu_and_mul, "only v2 support fuse_silu_and_mul"
    assert masked_m is None, "only v2 support masked_m"
    torch.ops.sgl_kernel.sgl_per_token_group_quant_8bit.default(
        input, output_q, output_s, group_size, eps, fp8_min, fp8_max, scale_ue8m0
    )


# For legacy usage
sgl_per_token_group_quant_fp8 = sgl_per_token_group_quant_8bit
sgl_per_token_group_quant_int8 = sgl_per_token_group_quant_8bit


def sgl_per_token_quant_fp8(
    input: torch.Tensor,
    output_q: torch.Tensor,
    output_s: torch.Tensor,
) -> None:
    torch.ops.sgl_kernel.sgl_per_token_quant_fp8.default(input, output_q, output_s)


def shuffle_rows(input_tensor, dst2src_map, output_tensor_shape):
    output_tensor = torch.empty(
        output_tensor_shape,
        device=input_tensor.device,
        dtype=input_tensor.dtype,
    )
    torch.ops.sgl_kernel.shuffle_rows.default(input_tensor, dst2src_map, output_tensor)
    return output_tensor
