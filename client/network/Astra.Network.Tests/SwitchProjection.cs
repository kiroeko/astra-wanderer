internal sealed class SwitchProjection
{
    public bool Open { get; set; }
    public double Angle { get; set; }
    public long Uses { get; set; }
    public string? Label { get; set; }
    public string? Hint { get; set; }
}

internal sealed class WrongProjection
{
    public string? Angle { get; set; }
    public string? Missing { get; set; }
}
