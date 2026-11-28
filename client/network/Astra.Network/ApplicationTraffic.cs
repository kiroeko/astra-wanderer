namespace Astra.Network;

/// <summary>Cumulative GNS application messages and payload bytes, grouped by direction and delivery mode.</summary>
/// <remarks>
/// Sent values count messages accepted by the native send endpoint. Acceptance does not imply arrival.
/// Received values count complete messages read from GNS before room protocol processing, using the
/// message's native delivery flag. Each application-level snapshot part counts as its own message.
/// Bytes include the serialized Astra message and exclude GNS and network headers and GNS retransmissions.
/// </remarks>
public readonly record struct ApplicationTraffic(
    ulong SentReliableMessages, ulong SentReliableBytes,
    ulong SentUnreliableMessages, ulong SentUnreliableBytes,
    ulong ReceivedReliableMessages, ulong ReceivedReliableBytes,
    ulong ReceivedUnreliableMessages, ulong ReceivedUnreliableBytes)
{
    internal ApplicationTraffic Add(ApplicationTraffic other) => new(
        SentReliableMessages + other.SentReliableMessages, SentReliableBytes + other.SentReliableBytes,
        SentUnreliableMessages + other.SentUnreliableMessages, SentUnreliableBytes + other.SentUnreliableBytes,
        ReceivedReliableMessages + other.ReceivedReliableMessages, ReceivedReliableBytes + other.ReceivedReliableBytes,
        ReceivedUnreliableMessages + other.ReceivedUnreliableMessages, ReceivedUnreliableBytes + other.ReceivedUnreliableBytes);
}
