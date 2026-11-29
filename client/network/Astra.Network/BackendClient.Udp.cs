namespace Astra.Network;

public sealed record BackendRoomSeatLocation(string AuthorityGeneration, BackendNode Node);

public sealed partial class BackendClient
{
    private sealed record UdpCredentials(string Authority, byte[] Certificate, DateTimeOffset ExpiresAt);
    private sealed record SeatLocation(string State, string? AuthorityGeneration, BackendNode? Node);

    /// <summary>Locate a room seat through the account API. A null result means the authority is being restored.</summary>
    public async Task<BackendRoomSeatLocation?> LocateRoomSeatAsync(string room, string character, CancellationToken stop = default)
    {
        var location = await AuthorizedAsync<SeatLocation>(HttpMethod.Get,
            $"v1/rooms/{Uri.EscapeDataString(room)}/members/{Uri.EscapeDataString(character)}/reconnect", null, stop);
        return location switch
        {
            { State: "ready", AuthorityGeneration: { Length: > 0 } generation, Node: { } node } => new(generation, node),
            { State: "recovering", AuthorityGeneration: null, Node: null } => null,
            _ => throw new IOException("The account server returned an invalid room location."),
        };
    }

    /// <summary>Install credentials for this process's native socket identity before dialing the target host.</summary>
    public async Task<DateTimeOffset> PrepareUdpAsync(BackendNode host, CancellationToken stop = default)
    {
        if (host.DirectIp)
            return DateTimeOffset.MaxValue;
        if (string.IsNullOrEmpty(host.UdpIdentity))
            throw new IOException("The room host did not advertise an authenticated UDP identity.");
        var request = NativeTransport.RequestCertificate();
        var credentials = await AuthorizedAsync<UdpCredentials>(HttpMethod.Post,
            $"v1/network/udp-certificate?node={Uri.EscapeDataString(host.Id)}", new { Request = request }, stop);
        stop.ThrowIfCancellationRequested();
        if (credentials.ExpiresAt <= DateTimeOffset.UtcNow)
            throw new IOException("The UDP certificate has already expired.");
        NativeTransport.InstallCertificate(credentials.Authority, credentials.Certificate);
        return credentials.ExpiresAt;
    }
}
