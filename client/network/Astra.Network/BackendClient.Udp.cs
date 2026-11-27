namespace Astra.Network;

public sealed partial class BackendClient
{
    private sealed record UdpCredentials(string Authority, byte[] Certificate, DateTimeOffset ExpiresAt);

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
