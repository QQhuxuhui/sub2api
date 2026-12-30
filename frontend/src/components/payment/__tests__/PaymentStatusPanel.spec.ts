import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const pollOrderStatus = vi.hoisted(() => vi.fn())
const cancelOrder = vi.hoisted(() => vi.fn())
const verifyOrder = vi.hoisted(() => vi.fn())
const showError = vi.hoisted(() => vi.fn())
const toCanvas = vi.hoisted(() => vi.fn())

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('@/stores/payment', () => ({
  usePaymentStore: () => ({
    pollOrderStatus,
  }),
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError,
  }),
}))

vi.mock('@/api/payment', () => ({
  paymentAPI: {
    cancelOrder,
    verifyOrder,
  },
}))

vi.mock('qrcode', () => ({
  default: {
    toCanvas,
  },
}))

import PaymentStatusPanel from '../PaymentStatusPanel.vue'

const orderFactory = (status: string) => ({
  id: 42,
  user_id: 9,
  amount: 88,
  pay_amount: 88,
  fee_rate: 0,
  payment_type: 'alipay',
  out_trade_no: 'sub2_20260420abcd1234',
  status,
  order_type: 'balance',
  created_at: '2026-04-20T12:00:00Z',
  expires_at: '2099-01-01T12:30:00Z',
  refund_amount: 0,
})

describe('PaymentStatusPanel', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    pollOrderStatus.mockReset()
    cancelOrder.mockReset()
    verifyOrder.mockReset()
    showError.mockReset()
    toCanvas.mockReset().mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('treats RECHARGING as a successful terminal state', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('RECHARGING'))

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(wrapper.text()).toContain('payment.result.success')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('shows reopen button in QR mode when payUrl is also available', async () => {
    const openSpy = vi.spyOn(window, 'open').mockReturnValue({ closed: false } as Window)

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        payUrl: 'https://pay.example.com/session/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    expect(wrapper.text()).toContain('payment.qr.openPayWindow')

    await wrapper.get('button.btn.btn-secondary.text-sm').trigger('click')
    expect(openSpy).toHaveBeenCalledWith(
      'https://pay.example.com/session/42',
      'paymentPopup',
      expect.any(String),
    )

    openSpy.mockRestore()
  })

  it('uses generic QR copy for custom methods that contain built-in names', async () => {
    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'card_alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()

    expect(wrapper.text()).toContain('payment.qr.scanToPay')
    expect(wrapper.text()).not.toContain('payment.qr.scanAlipay')
  })

  it('actively verifies a stuck pending order and settles it when upstream confirms payment', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('PENDING'))
    verifyOrder.mockResolvedValue({
      data: orderFactory('COMPLETED'),
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'wxpay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.text()).toContain('payment.result.success')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('actively verifies a pending USDT order', async () => {
    pollOrderStatus.mockResolvedValue({
      ...orderFactory('PENDING'),
      payment_type: 'usdt',
    })
    verifyOrder.mockResolvedValue({
      data: {
        ...orderFactory('COMPLETED'),
        payment_type: 'usdt',
      },
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: '',
        payUrl: 'https://pay.example.com/pay/checkout-counter/trade-1',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'usdt',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.emitted('success')).toHaveLength(1)

    wrapper.unmount()
  })

  it('shows the withdraw-this-much card only for a USDT-quoted order', async () => {
    pollOrderStatus.mockResolvedValue({ ...orderFactory('PENDING'), payment_type: 'usdt' })
    const mountPanel = (paymentType: string, currency: string, usdtAutoSettle = false) => mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: '',
        payUrl: 'https://pay.example.com/pay/checkout-counter/trade-1',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType,
        orderType: 'balance',
        payAmount: 150,
        currency,
        usdtNetwork: 'binance',
        usdtAutoSettle,
      },
      global: { stubs: { Icon: true } },
    })

    const usdt = mountPanel('usdt', 'USD', true)
    await flushPromises()
    expect(usdt.get('[data-test="usdt-transfer-amount"]').text()).toContain('150 USDT')
    expect(usdt.get('[data-test="usdt-transfer-amount"]').text()).toContain('BSC')
    expect(usdt.get('[data-test="usdt-transfer-rule"]').text()).toContain('payment.usdtQuote.feeDeducted')
    usdt.unmount()

    // Without automatic settlement the card must not promise that a short
    // payment completes by itself.
    const manual = mountPanel('usdt', 'USD', false)
    await flushPromises()
    expect(manual.get('[data-test="usdt-transfer-rule"]').text()).toContain('payment.usdtQuote.exactOnly')
    manual.unmount()

    const cnyQuoted = mountPanel('usdt', 'CNY')
    await flushPromises()
    expect(cnyQuoted.find('[data-test="usdt-transfer-card"]').exists()).toBe(false)
    cnyQuoted.unmount()

    const stripe = mountPanel('stripe', 'USD')
    await flushPromises()
    expect(stripe.find('[data-test="usdt-transfer-card"]').exists()).toBe(false)
    stripe.unmount()
  })

  describe('after a USDT order expires', () => {
    const mountUsdt = (usdtAutoSettle: boolean, msLeft = 5000) => mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        payAmount: 150,
        qrCode: '',
        payUrl: 'https://pay.example.com/42',
        expiresAt: new Date(Date.now() + msLeft).toISOString(),
        paymentType: 'usdt',
        currency: 'USD',
        usdtNetwork: 'binance',
        usdtAutoSettle,
      },
      global: { stubs: { Icon: true } },
    })
    const usdtOrder = (status: string) => ({ ...orderFactory(status), payment_type: 'usdt', pay_amount: 150 })
    const tick = async (ms: number) => { await vi.advanceTimersByTimeAsync(ms); await flushPromises() }

    it.each(['countdown', 'EXPIRED'])('keeps checking and turns into success (%s)', async (via) => {
      pollOrderStatus.mockResolvedValue(usdtOrder(via === 'EXPIRED' ? 'EXPIRED' : 'PENDING'))
      const wrapper = mountUsdt(true, via === 'EXPIRED' ? 60_000 : 5000)
      await tick(6000)
      expect(wrapper.text()).toContain('payment.usdtQuote.checkingDesc')
      expect(wrapper.text()).not.toContain('payment.qr.expired')
      const verified = verifyOrder.mock.calls.length

      pollOrderStatus.mockResolvedValue(usdtOrder('COMPLETED'))
      await tick(3000)
      expect(wrapper.text()).toContain('payment.result.success')
      expect(wrapper.emitted('success')).toHaveLength(1)
      expect(verifyOrder).toHaveBeenCalledTimes(verified)
      const polls = pollOrderStatus.mock.calls.length
      await tick(30_000)
      expect(pollOrderStatus).toHaveBeenCalledTimes(polls)
    })

    it('stops checking after 15 minutes', async () => {
      pollOrderStatus.mockResolvedValue(usdtOrder('EXPIRED'))
      const wrapper = mountUsdt(true)
      await tick(16 * 60 * 1000)
      const polls = pollOrderStatus.mock.calls.length
      expect(polls).toBeGreaterThan(250)
      await tick(60_000)
      expect(pollOrderStatus).toHaveBeenCalledTimes(polls)
      expect(wrapper.text()).toContain('payment.usdtQuote.checkingDesc')
    })

    it('does not promise anything for a failed order', async () => {
      pollOrderStatus.mockResolvedValue(usdtOrder('FAILED'))
      const wrapper = mountUsdt(true)
      await tick(9000)
      expect(wrapper.text()).toContain('payment.qr.expiredDesc')
      expect(pollOrderStatus).toHaveBeenCalledTimes(1)
    })

    it('stops at once when short payments are not settled automatically', async () => {
      pollOrderStatus.mockResolvedValue(usdtOrder('EXPIRED'))
      const wrapper = mountUsdt(false)
      await tick(9000)
      expect(wrapper.text()).toContain('payment.qr.expiredDesc')
      expect(pollOrderStatus).toHaveBeenCalledTimes(1)
    })

    it('names the waiting time that fits the order', async () => {
      pollOrderStatus.mockResolvedValue(usdtOrder('PENDING'))
      expect(mountUsdt(true, 60_000).text()).toContain('payment.usdtQuote.helpAuto')
      expect(mountUsdt(false, 60_000).text()).not.toContain('payment.usdtQuote.helpAuto')
    })
  })

  it('actively verifies a pending mobile Alipay precreate order', async () => {
    const originalLocation = window.location
    const originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { assign: vi.fn() },
    })
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => false,
    })
    pollOrderStatus.mockResolvedValue(orderFactory('PENDING'))
    verifyOrder.mockResolvedValue({ data: orderFactory('COMPLETED') })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        amount: 88,
        payAmount: 88,
        qrCode: 'https://qr.alipay.com/dynamic-order-42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
        outTradeNo: 'sub2_20260420abcd1234',
        mobileAlipayDeepLink: true,
      },
      global: { stubs: { Icon: true } },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.emitted('success')).toHaveLength(1)

    wrapper.unmount()
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
    if (originalHidden) Object.defineProperty(document, 'hidden', originalHidden)
  })

  it('actively verifies a pending desktop Alipay order', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('PENDING'))
    verifyOrder.mockResolvedValue({ data: orderFactory('COMPLETED') })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        amount: 88,
        payAmount: 88,
        qrCode: 'https://qr.alipay.com/desktop-order-42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
        outTradeNo: 'sub2_20260420abcd1234',
      },
      global: { stubs: { Icon: true } },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.emitted('success')).toHaveLength(1)

    wrapper.unmount()
  })

  it('keeps the QR fallback hidden until the Alipay app launch times out', async () => {
    const originalLocation = window.location
    const originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    const assign = vi.fn()
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { assign },
    })
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => false,
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        amount: 88,
        payAmount: 88,
        qrCode: 'https://qr.alipay.com/dynamic-order-42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
        outTradeNo: 'sub2_20260420abcd1234',
        mobileAlipayDeepLink: true,
      },
      global: { stubs: { Icon: true } },
    })

    await flushPromises()
    expect(assign).toHaveBeenCalledWith(expect.stringContaining('alipays://platformapi/startapp?saId=10000007&qrcode='))
    expect(wrapper.find('[data-test="alipay-qr-fallback"]').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(2200)
    await flushPromises()

    expect(wrapper.find('[data-test="alipay-qr-fallback"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('payment.qr.saveQRCode')
    expect(wrapper.text()).toContain('sub2_20260420abcd1234')
    expect(toCanvas).toHaveBeenCalledWith(expect.any(HTMLCanvasElement), 'https://qr.alipay.com/dynamic-order-42', expect.any(Object))

    wrapper.unmount()
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
    if (originalHidden) Object.defineProperty(document, 'hidden', originalHidden)
  })

  it('does not show the QR fallback after the page enters the background', async () => {
    const originalLocation = window.location
    const originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    let hidden = false
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { assign: vi.fn() },
    })
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => hidden,
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        amount: 88,
        payAmount: 88,
        qrCode: 'https://qr.alipay.com/dynamic-order-42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
        outTradeNo: 'sub2_20260420abcd1234',
        mobileAlipayDeepLink: true,
      },
      global: { stubs: { Icon: true } },
    })

    await flushPromises()
    hidden = true
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(2200)
    await flushPromises()

    expect(wrapper.find('[data-test="alipay-qr-fallback"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('payment.qr.alipayContinueInApp')

    wrapper.unmount()
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
    if (originalHidden) Object.defineProperty(document, 'hidden', originalHidden)
  })
})
