namespace Sample
{
    /// <summary>Tiny piece of game code for the sample tests.</summary>
    public static class Greeter
    {
        public static string Greet(string name) => string.IsNullOrWhiteSpace(name) ? "Hello!" : $"Hello, {name}!";
    }
}
