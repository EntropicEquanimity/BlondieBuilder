using NUnit.Framework;

namespace Sample.Tests
{
    public class GreeterTests
    {
        [Test]
        public void GreetsByName() => Assert.AreEqual("Hello, Ada!", Greeter.Greet("Ada"));

        [Test]
        public void GreetsAnyone() => Assert.AreEqual("Hello!", Greeter.Greet(" "));
    }
}
